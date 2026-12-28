package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
	"github.com/torr9522/n6-ui/database"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/logger"
	"github.com/torr9522/n6-ui/xray"
)

const (
	ConfigApplyStateApplied             = "applied"
	ConfigApplyStatePending             = "pending"
	ConfigApplyStateFailedUsingPrevious = "failed_using_previous"
	ConfigApplyStateFailedNotRunning    = "failed_not_running"
	ConfigApplyStateNotApplied          = "not_applied"
)

type XrayConfigApplyStatus struct {
	State               string `json:"state"`
	XrayRunning         bool   `json:"xrayRunning"`
	NeedRestart         bool   `json:"needRestart"`
	UsingPreviousConfig bool   `json:"usingPreviousConfig"`
	LastError           string `json:"lastError"`
	LastApplyAt         int64  `json:"lastApplyAt"`
	LastAppliedHash     string `json:"lastAppliedHash,omitempty"`
	LatestAttemptHash   string `json:"latestAttemptHash,omitempty"`
	QuarantinedCount    int    `json:"quarantinedCount,omitempty"`
}

var (
	applyStateMu          sync.RWMutex
	lastApplyFailed       bool
	lastApplyUsingPrev    bool
	lastApplyErrSanitized string
	lastApplyAtMilli      int64
	lastAppliedHash       string
	latestAttemptHash     string
	lastQuarantinedCount  int

	egressTestCacheMu sync.Mutex
	egressTestCache   = make(map[string]bool)

	sensitiveValRegex = regexp.MustCompile(`(?i)("?(?:password|pass|uuid|privateKey|publicKey|secret|token|key)"?\s*[:=]\s*"?)([^",\s}]+)`)
)

func sanitizeApplyError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	msg = sensitiveValRegex.ReplaceAllString(msg, "${1}***")
	if len(msg) > 500 {
		msg = msg[:500] + "..."
	}
	return msg
}

func recordApplySuccess(hash string, quarantinedCount int) {
	applyStateMu.Lock()
	defer applyStateMu.Unlock()
	lastApplyFailed = false
	lastApplyUsingPrev = false
	lastApplyErrSanitized = ""
	lastApplyAtMilli = time.Now().UnixMilli()
	if hash != "" {
		lastAppliedHash = hash
		latestAttemptHash = hash
	}
	lastQuarantinedCount = quarantinedCount
}

func recordApplyFailure(hash string, usingPrevious bool, err error) {
	applyStateMu.Lock()
	defer applyStateMu.Unlock()
	lastApplyFailed = true
	lastApplyUsingPrev = usingPrevious
	lastApplyErrSanitized = sanitizeApplyError(err)
	lastApplyAtMilli = time.Now().UnixMilli()
	if hash != "" {
		latestAttemptHash = hash
	}
}

func (s *XrayService) GetConfigApplyStatus() *XrayConfigApplyStatus {
	inProgress := applyInProgress.Load()
	running := s.IsXrayRunning()
	needRestart := isNeedXrayRestart.Load()

	applyStateMu.RLock()
	failed := lastApplyFailed
	usingPrev := lastApplyUsingPrev
	errMsg := lastApplyErrSanitized
	atMilli := lastApplyAtMilli
	appliedH := lastAppliedHash
	attemptH := latestAttemptHash
	qCount := lastQuarantinedCount
	applyStateMu.RUnlock()

	// Cross-check latest DB history so failure state survives page reloads or panel restarts
	if db := database.GetDB(); db != nil {
		hist := &n5model.XrayConfigHistory{}
		if err := db.Model(&n5model.XrayConfigHistory{}).Order("id desc").First(hist).Error; err == nil && hist.Id > 0 {
			if hist.ApplyStatus == "failed" && !failed && (atMilli == 0 || hist.CreatedAt >= atMilli) {
				failed = true
				usingPrev = running
				errMsg = sanitizeApplyError(errorString(hist.ApplyError))
				atMilli = hist.CreatedAt
				attemptH = hist.ConfigHash
			} else if hist.ApplyStatus == "applied" && appliedH == "" {
				appliedH = hist.ConfigHash
				if attemptH == "" {
					attemptH = hist.ConfigHash
				}
				if atMilli == 0 {
					atMilli = hist.CreatedAt
				}
			}
		}
	}

	if inProgress {
		return &XrayConfigApplyStatus{
			State:               ConfigApplyStatePending,
			XrayRunning:         running,
			NeedRestart:         true,
			UsingPreviousConfig: false,
			LastError:           "",
			LastApplyAt:         atMilli,
			LastAppliedHash:     appliedH,
			LatestAttemptHash:   attemptH,
			QuarantinedCount:    qCount,
		}
	}

	state := ConfigApplyStateApplied
	if failed {
		if running && usingPrev {
			state = ConfigApplyStateFailedUsingPrevious
		} else if running {
			state = ConfigApplyStateFailedUsingPrevious
			usingPrev = true
		} else {
			state = ConfigApplyStateFailedNotRunning
			usingPrev = false
		}
	} else if needRestart {
		state = ConfigApplyStatePending
	} else if !running {
		if errMsg != "" {
			state = ConfigApplyStateFailedNotRunning
		} else {
			state = ConfigApplyStateNotApplied
		}
	}

	return &XrayConfigApplyStatus{
		State:               state,
		XrayRunning:         running,
		NeedRestart:         needRestart,
		UsingPreviousConfig: usingPrev,
		LastError:           errMsg,
		LastApplyAt:         atMilli,
		LastAppliedHash:     appliedH,
		LatestAttemptHash:   attemptH,
		QuarantinedCount:    qCount,
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// findInvalidHistoricalEgresses is ONLY invoked when full merged xray.TestConfig fails.
// It tests each enabled N5 egress outbound individually (cached by id+hash) to quarantine
// Xray-invalid historical egresses without blocking unrelated healthy inbounds.
func findInvalidHistoricalEgresses() map[int]bool {
	db := database.GetDB()
	if db == nil {
		return nil
	}
	egresses := make([]*n5model.Egress, 0)
	if err := db.Model(&n5model.Egress{}).Where("enabled = ?", true).Order("id asc").Find(&egresses).Error; err != nil || len(egresses) == 0 {
		return nil
	}

	excluded := make(map[int]bool)
	for _, eg := range egresses {
		if eg == nil || strings.TrimSpace(eg.OutboundJSON) == "" {
			continue
		}
		sum := sha256.Sum256([]byte(eg.Protocol + "|" + eg.OutboundJSON))
		cacheKey := hex.EncodeToString(sum[:16])

		egressTestCacheMu.Lock()
		cachedValid, hasCache := egressTestCache[cacheKey]
		egressTestCacheMu.Unlock()

		if hasCache {
			if !cachedValid {
				excluded[eg.Id] = true
			}
			continue
		}

		// Build minimal standalone config containing freedom + this single outbound
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(eg.OutboundJSON), &obj); err != nil {
			excluded[eg.Id] = true
			continue
		}
		outbounds := []map[string]interface{}{
			{"tag": "direct", "protocol": "freedom", "settings": map[string]interface{}{}},
			obj,
		}
		obBytes, err := json.Marshal(outbounds)
		if err != nil {
			excluded[eg.Id] = true
			continue
		}
		minCfg := &xray.Config{
			OutboundConfigs: obBytes,
		}
		testErr := xray.TestConfig(minCfg)
		valid := testErr == nil
		egressTestCacheMu.Lock()
		egressTestCache[cacheKey] = valid
		egressTestCacheMu.Unlock()
		if !valid {
			logger.Warningf("quarantining Xray-invalid historical egress id=%d tag=%s err=%v", eg.Id, eg.Tag, testErr)
			excluded[eg.Id] = true
		}
	}
	if len(excluded) == 0 {
		return nil
	}
	return excluded
}
