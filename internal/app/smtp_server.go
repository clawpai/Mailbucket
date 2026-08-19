package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/emersion/go-sasl"
	smtpd "github.com/emersion/go-smtp"
)

type SMTPConfig struct {
	Addr     string
	Domain   string
	CertFile string
	KeyFile  string
}

type SMTPServer struct {
	server    *smtpd.Server
	tlsConfig *tls.Config
}

func (s *SMTPServer) TLSConfig() *tls.Config { return s.tlsConfig.Clone() }
func (s *SMTPServer) Serve(listener net.Listener) error {
	err := s.server.Serve(listener)
	if errors.Is(err, smtpd.ErrServerClosed) {
		return nil
	}
	return err
}
func (s *SMTPServer) Close() error                       { return s.server.Close() }
func (s *SMTPServer) Shutdown(ctx context.Context) error { return s.server.Shutdown(ctx) }

func (a *App) NewSMTPServer(cfg SMTPConfig) (*SMTPServer, error) {
	if cfg.Domain == "" {
		cfg.Domain = a.cfg.MailHost
	}
	certificate, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12,
		ServerName: cfg.Domain,
	}
	backend := &smtpBackend{app: a}
	server := smtpd.NewServer(backend)
	server.Addr = cfg.Addr
	server.Domain = cfg.Domain
	server.TLSConfig = tlsConfig
	server.ReadTimeout = 60 * time.Second
	server.WriteTimeout = 60 * time.Second
	server.MaxRecipients = 100
	server.MaxMessageBytes = 10 << 20
	server.MaxLineLength = 1 << 20
	// AUTH is still only accepted on the implicit TLS listener supplied by the
	// caller. This flag is needed because Serve() itself cannot infer wrapping.
	server.AllowInsecureAuth = true
	return &SMTPServer{server: server, tlsConfig: tlsConfig}, nil
}

type smtpBackend struct{ app *App }

func (b *smtpBackend) NewSession(_ *smtpd.Conn) (smtpd.Session, error) {
	return &smtpSession{app: b.app}, nil
}

type smtpSession struct {
	app           *App
	authenticated bool
	key           string
	master        bool
	from          string
	recipients    []string
}

func (s *smtpSession) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (s *smtpSession) Auth(mechanism string) (sasl.Server, error) {
	switch strings.ToUpper(mechanism) {
	case sasl.Plain:
		return sasl.NewPlainServer(func(_, _, password string) error { return s.authenticate(password) }), nil
	case sasl.Login:
		return &loginSASLServer{auth: func(_, password string) error { return s.authenticate(password) }}, nil
	default:
		return nil, smtpd.ErrAuthUnknownMechanism
	}
}

func (s *smtpSession) authenticate(password string) error {
	_, ok, master := s.app.keyInfo(password)
	if !ok {
		return smtpd.ErrAuthFailed
	}
	s.authenticated = true
	s.key = password
	s.master = master
	s.app.recordUsage(password, "smtp")
	return nil
}

func (s *smtpSession) Mail(from string, _ *smtpd.MailOptions) error {
	if !s.authenticated {
		return smtpd.ErrAuthRequired
	}
	if !validSingleAddress(from) {
		return smtpPermanent(550, "5.1.7", "invalid sender address")
	}
	_, domain, _ := strings.Cut(from, "@")
	active, _, _ := s.app.activeDomains()
	if !containsString(active, domain) {
		return smtpPermanent(550, "5.7.1", "relay denied (发件域名已停用、MX 无效或未接入)")
	}
	meta, _ := s.app.loadDomainMeta()
	if !containsString(stringSlice(meta["sending"]), domain) {
		return smtpPermanent(550, "5.7.1", "relay denied (该域名未配置发件权限)")
	}
	if !s.master && !s.app.domainAllowed(s.key, "x@"+domain) {
		return smtpPermanent(550, "5.7.1", "relay denied (Key 无此域名权限)")
	}
	s.from = from
	s.recipients = nil
	return nil
}

func (s *smtpSession) Rcpt(to string, _ *smtpd.RcptOptions) error {
	if !s.authenticated {
		return smtpd.ErrAuthRequired
	}
	if s.from == "" {
		return smtpPermanent(503, "5.5.1", "MAIL FROM required")
	}
	if !validSingleAddress(to) {
		return smtpPermanent(550, "5.1.3", "invalid recipient address")
	}
	s.recipients = append(s.recipients, to)
	return nil
}

func (s *smtpSession) Data(reader io.Reader) error {
	if !s.authenticated {
		return smtpd.ErrAuthRequired
	}
	if s.from == "" || len(s.recipients) == 0 {
		return smtpPermanent(503, "5.5.1", "sender and recipient required")
	}
	raw, err := io.ReadAll(io.LimitReader(reader, (10<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 10<<20 {
		return smtpPermanent(552, "5.3.4", "message too large")
	}
	_, domain, _ := strings.Cut(s.from, "@")
	s.app.sendMu.RLock()
	signer := s.app.dkimSigner
	sender := s.app.rawSender
	s.app.sendMu.RUnlock()
	if signer != nil {
		if signed, signErr := signer(raw, domain); signErr == nil && len(signed) > 0 {
			raw = signed
		}
	}
	totalRecipients := len(s.recipients)
	failed := 0
	for _, recipient := range s.recipients {
		_, targetDomain, _ := strings.Cut(recipient, "@")
		mx, mxErr := s.app.firstMX(targetDomain)
		if mxErr != nil {
			failed++
			_ = s.app.appendSendLog(newSendLog(s.from, recipient, messageSubject(raw), "fail: 无 MX"))
			continue
		}
		if sendErr := sender(mx, s.from, []string{recipient}, raw); sendErr != nil {
			failed++
			_ = s.app.appendSendLog(newSendLog(s.from, recipient, messageSubject(raw), "fail: "+truncateRunes(sendErr.Error(), 80)))
			continue
		}
		s.app.bumpStat("mails_sent", 1)
		_ = s.app.appendSendLog(newSendLog(s.from, recipient, messageSubject(raw), "ok"))
	}
	s.Reset()
	if failed == totalRecipients && failed > 0 {
		return smtpPermanent(451, "4.4.0", "all deliveries failed")
	}
	// Preserve old behavior: partial failures are accepted and visible in logs.
	return nil
}

func (s *smtpSession) Reset() {
	s.from = ""
	s.recipients = nil
}
func (s *smtpSession) Logout() error { s.Reset(); return nil }

func smtpPermanent(code int, enhanced, message string) error {
	parts := strings.Split(enhanced, ".")
	values := [3]int{}
	for i := 0; i < len(parts) && i < 3; i++ {
		_, _ = fmt.Sscanf(parts[i], "%d", &values[i])
	}
	return &smtpd.SMTPError{Code: code, EnhancedCode: smtpd.EnhancedCode(values), Message: message}
}

type loginSASLServer struct {
	step     int
	username string
	auth     func(username, password string) error
}

func (s *loginSASLServer) Next(response []byte) ([]byte, bool, error) {
	switch s.step {
	case 0:
		s.step = 1
		if len(response) > 0 {
			s.username = string(response)
			return []byte("Password:"), false, nil
		}
		return []byte("Username:"), false, nil
	case 1:
		if s.username == "" {
			s.username = string(response)
			s.step = 2
			return []byte("Password:"), false, nil
		}
		s.step = 3
		return nil, true, s.auth(s.username, string(response))
	case 2:
		s.step = 3
		return nil, true, s.auth(s.username, string(response))
	default:
		return nil, true, errors.New("unexpected LOGIN response")
	}
}

func messageSubject(raw []byte) string {
	text := string(raw)
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.ToLower(line), "subject:") {
			return truncateRunes(strings.TrimSpace(strings.TrimPrefix(line, "Subject:")), 60)
		}
		if line == "" {
			break
		}
	}
	return "(无主题)"
}

func (s *SMTPServer) ListenAndServeTLS() error { return s.server.ListenAndServeTLS() }

func ensureCertificateReadable(certFile, keyFile string) error {
	for _, path := range []string{certFile, keyFile} {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	}
	return nil
}
