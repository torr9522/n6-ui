package xray

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Workiva/go-datastructures/queue"
	"github.com/torr9522/n6-ui/util/common"
	statsservice "github.com/xtls/xray-core/app/stats/command"
	"google.golang.org/grpc"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var trafficRegex = regexp.MustCompile("(inbound|outbound)>>>([^>]+)>>>traffic>>>(downlink|uplink)")

func GetBinaryName() string {
	return fmt.Sprintf("xray-%s-%s", runtime.GOOS, runtime.GOARCH)
}

func GetBinaryPath() string {
	return "bin/" + GetBinaryName()
}

func GetConfigPath() string {
	return "bin/config.json"
}

func GetGeositePath() string {
	return "bin/geosite.dat"
}

func GetGeoipPath() string {
	return "bin/geoip.dat"
}

func stopProcess(p *Process) {
	p.Stop()
}

type Process struct {
	*process
}

func NewProcess(xrayConfig *Config) *Process {
	p := &Process{newProcess(xrayConfig)}
	runtime.SetFinalizer(p, stopProcess)
	return p
}

type process struct {
	cmd     *exec.Cmd
	stateMu sync.RWMutex
	running bool

	version string
	apiPort int

	config  *Config
	lines   *queue.Queue
	exitErr error
}

func newProcess(config *Config) *process {
	return &process{
		version: "Unknown",
		config:  config,
		lines:   queue.New(100),
	}
}

func (p *process) IsRunning() bool {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	return p.running
}

func (p *process) GetErr() error {
	p.stateMu.RLock()
	defer p.stateMu.RUnlock()
	return p.exitErr
}

func (p *process) GetResult() string {
	exitErr := p.GetErr()
	if p.lines.Empty() && exitErr != nil {
		return exitErr.Error()
	}
	items, _ := p.lines.TakeUntil(func(item interface{}) bool {
		return true
	})
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, item.(string))
	}
	return strings.Join(lines, "\n")
}

func (p *process) GetVersion() string {
	return p.version
}

func (p *Process) GetAPIPort() int {
	return p.apiPort
}

func (p *Process) GetConfig() *Config {
	return p.config
}

func (p *process) refreshAPIPort() {
	for _, inbound := range p.config.InboundConfigs {
		if inbound.Tag == "api" {
			p.apiPort = inbound.Port
			break
		}
	}
}

var (
	cachedXrayVersionMu   sync.RWMutex
	cachedXrayVersionKey  string
	cachedXrayVersionVal  string
)

func (p *process) refreshVersion() {
	binPath := GetBinaryPath()
	cacheKey := ""
	if info, err := os.Stat(binPath); err == nil {
		cacheKey = fmt.Sprintf("%s|%d|%d", binPath, info.Size(), info.ModTime().UnixNano())
		cachedXrayVersionMu.RLock()
		if cachedXrayVersionKey == cacheKey && cachedXrayVersionVal != "" {
			p.version = cachedXrayVersionVal
			cachedXrayVersionMu.RUnlock()
			return
		}
		cachedXrayVersionMu.RUnlock()
	}
	cmd := exec.Command(binPath, "-version")
	data, err := cmd.Output()
	if err != nil {
		p.version = "Unknown"
	} else {
		datas := bytes.Split(data, []byte(" "))
		if len(datas) <= 1 {
			p.version = "Unknown"
		} else {
			p.version = string(datas[1])
			if cacheKey != "" {
				cachedXrayVersionMu.Lock()
				cachedXrayVersionKey = cacheKey
				cachedXrayVersionVal = p.version
				cachedXrayVersionMu.Unlock()
			}
		}
	}
}

func TestConfig(config *Config) error {
	if err := prepareLogDirectories(config); err != nil {
		return err
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return common.NewErrorf("marshal xray config failed: %v", err)
	}
	tmpFile, err := os.CreateTemp("", "x-ui-xray-test-*.json")
	if err != nil {
		return common.NewErrorf("create temp config failed: %v", err)
	}
	defer func() {
		_ = os.Remove(tmpFile.Name())
	}()
	if _, err = tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return common.NewErrorf("write temp config failed: %v", err)
	}
	_ = tmpFile.Close()

	cmd := exec.Command(GetBinaryPath(), "run", "-test", "-c", tmpFile.Name())
	output, err := cmd.CombinedOutput()
	if err != nil {
		return common.NewErrorf("xray config test failed: %v, output: %s", err, string(output))
	}
	return nil
}

type fileLogConfig struct {
	Access string `json:"access"`
	Error  string `json:"error"`
}

func prepareLogDirectories(config *Config) error {
	logConfig := bytes.TrimSpace(config.LogConfig)
	if len(logConfig) == 0 || bytes.Equal(logConfig, []byte("null")) {
		return nil
	}

	logPaths := &fileLogConfig{}
	if err := json.Unmarshal(logConfig, logPaths); err != nil {
		return common.NewErrorf("parse xray log config failed: %v", err)
	}

	for _, path := range []string{logPaths.Access, logPaths.Error} {
		if path == "" {
			continue
		}
		dir := filepath.Dir(path)
		if dir == "." || dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return common.NewErrorf("create xray log directory <%v> failed: %v", dir, err)
		}
	}
	return nil
}

func (p *process) Start() (err error) {
	if p.IsRunning() {
		return errors.New("xray is already running")
	}

	defer func() {
		if err != nil {
			p.stateMu.Lock()
			p.exitErr = err
			p.stateMu.Unlock()
		}
	}()

	err = prepareLogDirectories(p.config)
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(p.config, "", "  ")
	if err != nil {
		return common.NewErrorf("生成 xray 配置文件失败: %v", err)
	}
	configPath := GetConfigPath()
	err = os.WriteFile(configPath, data, fs.ModePerm)
	if err != nil {
		return common.NewErrorf("写入配置文件失败: %v", err)
	}

	cmd := exec.Command(GetBinaryPath(), "-c", configPath)
	p.cmd = cmd

	stdReader, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	errReader, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	go func() {
		defer func() {
			common.Recover("")
			stdReader.Close()
		}()
		reader := bufio.NewReaderSize(stdReader, 8192)
		for {
			line, _, err := reader.ReadLine()
			if err != nil {
				return
			}
			if p.lines.Len() >= 100 {
				p.lines.Get(1)
			}
			p.lines.Put(string(line))
		}
	}()

	go func() {
		defer func() {
			common.Recover("")
			errReader.Close()
		}()
		reader := bufio.NewReaderSize(errReader, 8192)
		for {
			line, _, err := reader.ReadLine()
			if err != nil {
				return
			}
			if p.lines.Len() >= 100 {
				p.lines.Get(1)
			}
			p.lines.Put(string(line))
		}
	}()

	if err := cmd.Start(); err != nil {
		return err
	}
	p.stateMu.Lock()
	p.running = true
	p.exitErr = nil
	p.stateMu.Unlock()
	go func() {
		err := cmd.Wait()
		p.stateMu.Lock()
		p.running = false
		p.exitErr = err
		p.stateMu.Unlock()
	}()

	p.refreshVersion()
	p.refreshAPIPort()

	time.Sleep(300 * time.Millisecond)
	if !p.IsRunning() {
		if exitErr := p.GetErr(); exitErr != nil {
			return exitErr
		}
		return errors.New("xray exited unexpectedly during startup")
	}

	return nil
}

func (p *process) Stop() error {
	p.stateMu.RLock()
	running := p.running
	cmd := p.cmd
	p.stateMu.RUnlock()
	if !running || cmd == nil || cmd.Process == nil {
		return errors.New("xray is not running")
	}
	return cmd.Process.Kill()
}

func (p *process) GetTraffic(reset bool) ([]*Traffic, error) {
	if p.apiPort == 0 {
		return nil, common.NewError("xray api port wrong:", p.apiPort)
	}
	conn, err := grpc.Dial(fmt.Sprintf("127.0.0.1:%v", p.apiPort), grpc.WithInsecure())
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	client := statsservice.NewStatsServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()
	request := &statsservice.QueryStatsRequest{
		Reset_: reset,
	}
	resp, err := client.QueryStats(ctx, request)
	if err != nil {
		return nil, err
	}
	tagTrafficMap := map[string]*Traffic{}
	traffics := make([]*Traffic, 0)
	for _, stat := range resp.GetStat() {
		matchs := trafficRegex.FindStringSubmatch(stat.Name)
		isInbound := matchs[1] == "inbound"
		tag := matchs[2]
		isDown := matchs[3] == "downlink"
		if tag == "api" {
			continue
		}
		traffic, ok := tagTrafficMap[tag]
		if !ok {
			traffic = &Traffic{
				IsInbound: isInbound,
				Tag:       tag,
			}
			tagTrafficMap[tag] = traffic
			traffics = append(traffics, traffic)
		}
		if isDown {
			traffic.Down = stat.Value
		} else {
			traffic.Up = stat.Value
		}
	}

	return traffics, nil
}
