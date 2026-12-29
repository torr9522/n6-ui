package web

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/torr9522/n6-ui/logger"
)

const (
	defaultPanelCertCheckInterval = 30 * time.Second
	defaultPanelCertWarnInterval  = 10 * time.Minute
)

type panelCertStamp struct {
	certReal  string
	keyReal   string
	certMtime time.Time
	certSize  int64
	keyMtime  time.Time
	keySize   int64
}

type tlsCertReloader struct {
	certFile string
	keyFile  string

	checkInterval time.Duration
	warnInterval  time.Duration
	now           func() time.Time

	mu          sync.Mutex
	cert        *tls.Certificate
	stamp       panelCertStamp
	lastChecked time.Time
	lastWarnAt  time.Time
	lastWarnMsg string
}

func newTLSCertReloader(certFile, keyFile string) (*tlsCertReloader, error) {
	r := &tlsCertReloader{
		certFile:      certFile,
		keyFile:       keyFile,
		checkInterval: defaultPanelCertCheckInterval,
		warnInterval:  defaultPanelCertWarnInterval,
		now:           time.Now,
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	stamp, _ := r.readStamp()
	r.cert = &cert
	r.stamp = stamp
	r.lastChecked = r.now()
	return r, nil
}

func (r *tlsCertReloader) readStamp() (panelCertStamp, error) {
	cReal, err := filepath.EvalSymlinks(r.certFile)
	if err != nil {
		return panelCertStamp{}, err
	}
	kReal, err := filepath.EvalSymlinks(r.keyFile)
	if err != nil {
		return panelCertStamp{}, err
	}
	cInfo, err := os.Stat(cReal)
	if err != nil {
		return panelCertStamp{}, err
	}
	kInfo, err := os.Stat(kReal)
	if err != nil {
		return panelCertStamp{}, err
	}
	return panelCertStamp{
		certReal:  cReal,
		keyReal:   kReal,
		certMtime: cInfo.ModTime(),
		certSize:  cInfo.Size(),
		keyMtime:  kInfo.ModTime(),
		keySize:   kInfo.Size(),
	}, nil
}

func (r *tlsCertReloader) maybeWarnLocked(now time.Time, msg string) {
	if msg == r.lastWarnMsg && !r.lastWarnAt.IsZero() && now.Sub(r.lastWarnAt) < r.warnInterval {
		return
	}
	r.lastWarnMsg = msg
	r.lastWarnAt = now
	logger.Warning(msg)
}

func (r *tlsCertReloader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	if r.checkInterval > 0 && !r.lastChecked.IsZero() && now.Sub(r.lastChecked) < r.checkInterval {
		return r.cert, nil
	}
	r.lastChecked = now

	stamp, err := r.readStamp()
	if err != nil {
		r.maybeWarnLocked(now, "panel HTTPS cert reload stat failed (keeping last valid cert): "+err.Error())
		return r.cert, nil
	}
	if stamp == r.stamp {
		return r.cert, nil
	}

	newCert, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		r.maybeWarnLocked(now, "panel HTTPS cert reload load failed (keeping last valid cert): "+err.Error())
		return r.cert, nil
	}
	r.cert = &newCert
	r.stamp = stamp
	r.lastWarnMsg = ""
	r.lastWarnAt = time.Time{}
	logger.Info("panel HTTPS certificate reloaded from disk:", r.certFile)
	return r.cert, nil
}
