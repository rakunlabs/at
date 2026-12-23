package mailer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// smtpTLSConfig is replaced by tests that use their own certificate.
var smtpTLSConfig = func(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

func sendSMTP(ctx context.Context, server service.MailServer, m Message) error {
	from, to, body, err := compose(server, m)
	if err != nil {
		return err
	}
	c := server.SMTP
	tlsConfig := smtpTLSConfig(c.Host)
	tlsConfig.InsecureSkipVerify = tlsConfig.InsecureSkipVerify || c.InsecureSkipVerify
	address := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	conn, err := dialSMTP(ctx, c.Proxy, address)
	if err != nil {
		return temporaryError{fmt.Errorf("reach SMTP server: %w", err)}
	}
	defer conn.Close() //nolint:errcheck
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if c.Security == service.MailSecurityTLS {
		secure := tls.Client(conn, tlsConfig)
		if err := secure.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("SMTP TLS handshake: %w", err)
		}
		conn = secure
	}
	client, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return smtpError("greeting", err)
	}
	defer client.Close() //nolint:errcheck
	if host, err := os.Hostname(); err == nil && host != "" {
		if err := client.Hello(host); err != nil {
			return smtpError("greeting", err)
		}
	}
	if c.Security == service.MailSecurityStartTLS || c.Security == service.MailSecurityAuto {
		ok, _ := client.Extension("STARTTLS")
		if !ok && c.Security == service.MailSecurityStartTLS {
			// Never continue in clear text when the server stops offering TLS.
			return errors.New("the SMTP server does not offer STARTTLS")
		}
		if !ok {
			return deliverSMTP(client, c, from, to, body)
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("SMTP STARTTLS: %w", err)
		}
	}
	return deliverSMTP(client, c, from, to, body)
}

func dialSMTP(ctx context.Context, proxy, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if proxy == "" {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	u, err := url.Parse(proxy)
	if err != nil {
		return nil, errors.New("invalid proxy URL")
	}
	return dialViaProxy(ctx, u, address)
}

// deliverSMTP signs in and sends. PlainAuth and loginAuth refuse to send a
// password over an unencrypted connection, except to this host.
func deliverSMTP(client *smtp.Client, c service.MailSMTPSettings, from string, to []string, body []byte) error {
	if c.Username != "" {
		ok, mechanisms := client.Extension("AUTH")
		if !ok {
			return errors.New("the SMTP server does not offer authentication")
		}
		auth := smtp.PlainAuth("", c.Username, c.Password, c.Host)
		offered := strings.Fields(strings.ToUpper(mechanisms))
		if !contains(offered, "PLAIN") && contains(offered, "LOGIN") {
			auth = &loginAuth{username: c.Username, password: c.Password}
		}
		if err := client.Auth(auth); err != nil {
			return smtpError("sign-in", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return smtpError("sender", err)
	}
	for _, address := range to {
		if err := client.Rcpt(address); err != nil {
			return smtpError("recipient "+address, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return smtpError("message", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("write SMTP message: %w", err)
	}
	if err := w.Close(); err != nil {
		return smtpError("message", err)
	}
	// The message is accepted; a failed QUIT must not cause a second copy.
	_ = client.Quit()
	return nil
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// smtpError retries only what the server itself called temporary (4xx).
func smtpError(step string, err error) error {
	wrapped := fmt.Errorf("SMTP %s: %w", step, err)
	var reply *textproto.Error
	if errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 500 {
		return temporaryError{wrapped}
	}
	return wrapped
}

// loginAuth is the LOGIN mechanism, which some servers offer instead of PLAIN.
type loginAuth struct{ username, password string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(prompt))) {
	case "username:":
		return []byte(a.username), nil
	case "password:":
		return []byte(a.password), nil
	}
	return nil, errors.New("unexpected LOGIN prompt")
}
