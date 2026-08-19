package app_test

import (
	"bufio"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/smtp"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/clawpai/mailbucket/internal/app"
)

func TestImplicitTLSSMTPAuthAndRelay(t *testing.T) {
	f := newFixture(t)
	certFile, keyFile := makeTestCertificate(t, f.root)
	var sent []capturedSend
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error {
		sent = append(sent, capturedSend{MX: mx, From: from, To: append([]string(nil), to...), Raw: append([]byte(nil), raw...)})
		return nil
	})
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		if domain == "recipient.test" {
			return []string{"10 mx.recipient.test."}, nil
		}
		return nil, errors.New("not found")
	})
	f.application.SetDKIMSignerForTest(func(raw []byte, domain string) ([]byte, error) {
		return append([]byte("DKIM-Signature: smtp-test\r\n"), raw...), nil
	})

	server, err := f.application.NewSMTPServer(app.SMTPConfig{
		Addr: "127.0.0.1:0", Domain: "mail.example.com",
		CertFile: certFile, KeyFile: keyFile,
	})
	if err != nil {
		t.Fatalf("NewSMTPServer: %v", err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
		select {
		case <-serveDone:
		case <-time.After(2 * time.Second):
			t.Error("SMTP server did not stop")
		}
	})

	client := dialSMTPSSL(t, listener.Addr().String())
	if ok, _ := client.Extension("AUTH"); !ok {
		t.Fatal("AUTH not advertised")
	}
	if err := client.Auth(smtp.PlainAuth("", "anything@example.com", masterKey, "mail.example.com")); err != nil {
		t.Fatalf("master auth: %v", err)
	}
	if err := client.Mail("notice@example.com"); err != nil {
		t.Fatalf("MAIL FROM: %v", err)
	}
	if err := client.Rcpt("user@recipient.test"); err != nil {
		t.Fatalf("RCPT TO: %v", err)
	}
	writer, err := client.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = writer.Write([]byte("From: notice@example.com\r\nTo: user@recipient.test\r\nSubject: SMTP test\r\n\r\nbody\r\n"))
	if err := writer.Close(); err != nil {
		t.Fatalf("DATA close: %v", err)
	}
	_ = client.Quit()

	if len(sent) != 1 || sent[0].MX != "mx.recipient.test" || sent[0].From != "notice@example.com" {
		t.Fatalf("sent=%#v", sent)
	}
	if !strings.HasPrefix(string(sent[0].Raw), "DKIM-Signature: smtp-test\r\n") {
		t.Fatalf("DKIM missing: %q", sent[0].Raw)
	}
}

func TestImplicitTLSSMTPRejectsBadAuthAndUnauthorizedFromDomain(t *testing.T) {
	f := newFixture(t)
	certFile, keyFile := makeTestCertificate(t, f.root)
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error { return nil })
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		return []string{"10 mx.example."}, nil
	})
	server, err := f.application.NewSMTPServer(app.SMTPConfig{Addr: "127.0.0.1:0", Domain: "mail.example.com", CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	defer listener.Close()

	bad := dialSMTPSSL(t, listener.Addr().String())
	if err := bad.Auth(smtp.PlainAuth("", "user", "wrong", "mail.example.com")); err == nil || !strings.Contains(err.Error(), "535") {
		t.Fatalf("bad auth error=%v", err)
	}
	_ = bad.Close()

	// Child key restricted to example.net can authenticate, but cannot send from
	// example.com and example.net currently has no sending permission.
	child := dialSMTPSSL(t, listener.Addr().String())
	if err := child.Auth(smtp.PlainAuth("", "any", childKey, "mail.example.com")); err != nil {
		t.Fatalf("child auth: %v", err)
	}
	if err := child.Mail("notice@example.com"); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("child cross-domain MAIL error=%v", err)
	}
	if err := child.Mail("notice@example.net"); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("no sending permission MAIL error=%v", err)
	}
	_ = child.Close()

	master := dialSMTPSSL(t, listener.Addr().String())
	if err := master.Auth(smtp.PlainAuth("", "any", masterKey, "mail.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := master.Mail("notice@disabled.test"); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("disabled domain MAIL error=%v", err)
	}
	_ = master.Close()
}

func TestImplicitTLSSMTPReturnsFailureWhenAllRecipientsFail(t *testing.T) {
	f := newFixture(t)
	certFile, keyFile := makeTestCertificate(t, f.root)
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error {
		return errors.New("downstream rejected")
	})
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		return []string{"10 mx.example."}, nil
	})
	f.application.SetDKIMSignerForTest(func(raw []byte, domain string) ([]byte, error) { return raw, nil })
	server, err := f.application.NewSMTPServer(app.SMTPConfig{Addr: "127.0.0.1:0", Domain: "mail.example.com", CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	defer listener.Close()

	client := dialSMTPSSL(t, listener.Addr().String())
	defer client.Close()
	if err := client.Auth(smtp.PlainAuth("", "any", masterKey, "mail.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := client.Mail("notice@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := client.Rcpt("user@recipient.test"); err != nil {
		t.Fatal(err)
	}
	writer, err := client.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = writer.Write([]byte("From: notice@example.com\r\nTo: user@recipient.test\r\nSubject: fail test\r\n\r\nbody\r\n"))
	if err := writer.Close(); err == nil || !strings.Contains(err.Error(), "451") {
		t.Fatalf("DATA close error=%v; want SMTP 451", err)
	}
}

func TestImplicitTLSSMTPAuthLogin(t *testing.T) {
	f := newFixture(t)
	certFile, keyFile := makeTestCertificate(t, f.root)
	server, err := f.application.NewSMTPServer(app.SMTPConfig{Addr: "127.0.0.1:0", Domain: "mail.example.com", CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", server.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	defer listener.Close()

	conn, err := tls.Dial("tcp", listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, ServerName: "mail.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	readCode := func(want string) string {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(line, want) {
			t.Fatalf("SMTP line=%q want prefix=%q", line, want)
		}
		return line
	}
	write := func(line string) {
		t.Helper()
		if _, err := conn.Write([]byte(line + "\r\n")); err != nil {
			t.Fatal(err)
		}
	}
	readCode("220")
	write("EHLO test")
	for {
		line := readCode("250")
		if len(line) < 4 || line[3] == ' ' {
			break
		}
	}
	write("AUTH LOGIN")
	readCode("334")
	write(base64.StdEncoding.EncodeToString([]byte("any-user")))
	readCode("334")
	write(base64.StdEncoding.EncodeToString([]byte(masterKey)))
	readCode("235")
	write("QUIT")
	readCode("221")
}

func dialSMTPSSL(t *testing.T, address string) *smtp.Client {
	t.Helper()
	conn, err := tls.Dial("tcp", address, &tls.Config{InsecureSkipVerify: true, ServerName: "mail.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	client, err := smtp.NewClient(conn, "mail.example.com")
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return client
}

func makeTestCertificate(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "mail.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"mail.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := dir + "/smtp.crt"
	keyFile := dir + "/smtp.key"
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

var _ net.Listener
