package control

import (
	"crypto/x509"
	"net"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// guard lets a request on HTTP or HTTPS through to next if it has the token and does not
// come from a web page. A Unix socket needs none of this, because only its user can open
// it, and no browser can.
type guard struct {
	next  http.Handler
	token tokenCheck
	// host is the one of control.address.
	host string
	// cert is the certificate for HTTPS, or nil.
	cert   *x509.Certificate
	logger *zap.Logger
}

func newGuard(next http.Handler, token, host string, cert *x509.Certificate, logger *zap.Logger) *guard {
	return &guard{
		next: next, token: newTokenCheck(token), host: host, cert: cert,
		// Whoever tries tokens must not fill the disk.
		logger: logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, time.Minute, 1, 0)
		})),
	}
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(code int, why string) {
		g.logger.Warn("Refused a request to the controller", zap.String("reason", why), zap.String("client", r.RemoteAddr))
		answer(w, code, answerError{why})
	}
	// A page whose name was made to resolve to this machine (DNS rebinding) is of the
	// same origin for the browser, but its requests still have that name.
	if !g.allowedHost(r.Host) {
		refuse(http.StatusForbidden, "the Host header is not a name of this controller")
		return
	}
	// A browser sends one of these with every request that a page makes to elsewhere.
	if site := r.Header.Get("Sec-Fetch-Site"); len(r.Header.Values("Origin")) > 0 || site != "" && site != "none" {
		refuse(http.StatusForbidden, "requests from web pages are not allowed")
		return
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !g.token.matches(token) || !strings.EqualFold(scheme, "Bearer") {
		w.Header().Set("WWW-Authenticate", "Bearer")
		refuse(http.StatusUnauthorized, "the request needs the token of the controller as Authorization: Bearer")
		return
	}
	g.next.ServeHTTP(w, r)
}

func (g *guard) allowedHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	switch {
	case host == "":
		return false
	case net.ParseIP(host) != nil: // No name, so nobody can make it resolve to elsewhere.
		return true
	case strings.EqualFold(host, "localhost"), strings.EqualFold(host, strings.TrimSuffix(g.host, ".")):
		return true
	}
	return g.cert != nil && g.cert.VerifyHostname(host) == nil
}
