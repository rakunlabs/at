package mailer

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// fakeSMTP accepts one connection and returns everything the client sent.
func fakeSMTP(t *testing.T, cert *tls.Config, extensions []string, rcptReply string) (string, int, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	out := make(chan string, 1)
	go func() {
		var log strings.Builder
		defer func() { out <- log.String() }()
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		r := bufio.NewReader(conn)
		say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
		say("220 test")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			log.WriteString(line)
			switch verb := strings.ToUpper(strings.Fields(line)[0]); verb {
			case "EHLO":
				lines := append([]string{"test"}, extensions...)
				for i, e := range lines {
					sep := "-"
					if i == len(lines)-1 {
						sep = " "
					}
					say("250" + sep + e)
				}
			case "STARTTLS":
				say("220 go")
				secure := tls.Server(conn, cert)
				if secure.Handshake() != nil {
					return
				}
				log.WriteString("<TLS>\n")
				conn, r = secure, bufio.NewReader(secure)
			case "AUTH":
				say("235 ok")
			case "RCPT":
				say(rcptReply)
			case "DATA":
				say("354 go")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if line == ".\r\n" {
						break
					}
					log.WriteString(line)
				}
				say("250 queued")
			case "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	addr := l.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, out
}

func smtpSettings(host string, port int) service.MailSettings {
	s := service.DefaultMailSettings()
	s.Enabled, s.From, s.FromName = true, "at@example.com", "AT Şirket"
	s.SMTP = service.MailSMTPSettings{Host: host, Port: port, Security: service.MailSecurityStartTLS, Username: "u", Password: "p"}
	return s
}

func TestSMTPStartTLS(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	defer srv.Close()
	old := smtpTLSConfig
	smtpTLSConfig = func(string) *tls.Config {
		return &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, ServerName: "example.com"}
	}
	defer func() { smtpTLSConfig = old }()
	host, port, out := fakeSMTP(t, &tls.Config{Certificates: srv.TLS.Certificates}, []string{"STARTTLS", "AUTH PLAIN"}, "250 ok")
	if err := Send(t.Context(), smtpSettings(host, port).MailServer, Message{ID: "id1", To: []string{"a@example.org"}, Subject: "Yeni giriş", Text: "Merhaba dünya\n.\nson"}); err != nil {
		t.Fatal(err)
	}
	log := <-out
	tlsAt, authAt := strings.Index(log, "<TLS>"), strings.Index(log, "AUTH PLAIN")
	if tlsAt < 0 || authAt < tlsAt {
		t.Fatalf("credentials were not protected by TLS:\n%s", log)
	}
	for _, want := range []string{"MAIL FROM:<at@example.com>", "RCPT TO:<a@example.org>", "Message-ID: <id1@example.com>", "Subject: =?UTF-8?q?", "Merhaba d=C3=BCnya"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q in:\n%s", want, log)
		}
	}
}

func TestSMTPRefusesDowngradeAndClassifiesFailures(t *testing.T) {
	host, port, out := fakeSMTP(t, nil, []string{"AUTH PLAIN"}, "250 ok")
	err := Send(t.Context(), smtpSettings(host, port).MailServer, Message{To: []string{"a@example.org"}, Subject: "s", Text: "t"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("downgrade: %v", err)
	}
	if log := <-out; strings.Contains(log, "AUTH") {
		t.Fatalf("credentials sent in clear text:\n%s", log)
	}
	for reply, retry := range map[string]bool{"450 later": true, "550 unknown": false} {
		host, port, _ := fakeSMTP(t, nil, nil, reply)
		s := smtpSettings(host, port)
		s.SMTP.Security, s.SMTP.Username, s.SMTP.Password = service.MailSecurityNone, "", ""
		err := Send(t.Context(), s.MailServer, Message{To: []string{"a@example.org"}, Subject: "s", Text: "t"})
		if _, temporary := err.(temporaryError); err == nil || temporary != retry {
			t.Errorf("%s: retry=%v err=%v", reply, temporary, err)
		}
	}
}

type fixedStore struct{ s service.MailSettings }

func (f fixedStore) GetMailSettings(context.Context) (*service.MailSettings, error) { return &f.s, nil }
func (f fixedStore) SaveMailSettings(context.Context, service.MailSettings) (*service.MailSettings, error) {
	return nil, fmt.Errorf("unused")
}

func TestNightmailRetriesWithTheSameKey(t *testing.T) {
	var calls atomic.Int32
	keys, bodies := make(chan string, 4), make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/emails/send" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("request: %s %v", r.URL.Path, r.Header)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		keys <- r.Header.Get("Idempotency-Key")
		bodies <- body
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(202)
	}))
	defer srv.Close()
	s := service.DefaultMailSettings()
	s.Enabled, s.Provider, s.From = true, service.MailProviderNightmail, "at@example.com"
	s.Nightmail = service.MailNightmailSettings{BaseURL: srv.URL, APIKey: "key"}
	m := NewService(fixedStore{s})
	m.retryDelay = time.Millisecond
	m.Start(t.Context())
	m.Enqueue(func(context.Context) (Message, error) {
		return Message{To: []string{"a@example.org"}, Subject: "s", Text: "t", AutoGenerated: true}, nil
	})
	first, second := <-keys, <-keys
	if first == "" || first != second {
		t.Fatalf("idempotency keys: %q %q", first, second)
	}
	body := <-bodies
	if body["from"] != "at@example.com" || body["fromName"] != "AT" || body["text"] != "t" || body["to"].([]any)[0] != "a@example.org" {
		t.Fatalf("body: %v", body)
	}
	if body["autoSubmitted"] != "auto-generated" || body["headers"] != nil {
		t.Fatalf("auto-generated mail: %v", body)
	}
}

func TestNightmailReportsRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(403)
		_, _ = io.WriteString(w, `{"error":{"code":"SENDER_NOT_ALLOWED","message":"verify the domain"}}`)
	}))
	defer srv.Close()
	s := service.DefaultMailSettings()
	s.Provider, s.From = service.MailProviderNightmail, "at@example.com"
	s.Nightmail = service.MailNightmailSettings{BaseURL: srv.URL, APIKey: "key"}
	err := Send(t.Context(), s.MailServer, Message{To: []string{"a@example.org"}, Subject: "s", Text: "t"})
	if _, temporary := err.(temporaryError); err == nil || temporary || !strings.Contains(err.Error(), "SENDER_NOT_ALLOWED") {
		t.Fatalf("refusal: %v", err)
	}
}

func TestMailSettingsValidation(t *testing.T) {
	base := smtpSettings("smtp.example.com", 587)
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*service.MailSettings){
		"header injection": func(s *service.MailSettings) { s.FromName = "x\r\nBcc: a@b.c" },
		"display name":     func(s *service.MailSettings) { s.From = "AT <at@example.com>" },
		"clear password":   func(s *service.MailSettings) { s.SMTP.Security = service.MailSecurityNone },
		"host with scheme": func(s *service.MailSettings) { s.SMTP.Host = "smtp://example.com" },
		"half credentials": func(s *service.MailSettings) { s.SMTP.Password = "" },
		"plain http": func(s *service.MailSettings) {
			s.Provider = "nightmail"
			s.Nightmail = service.MailNightmailSettings{BaseURL: "http://mail.example.com", APIKey: "k"}
		},
	} {
		s := base
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	masked := base.Redacted()
	if masked.SMTP.Password != service.MailSecretMask {
		t.Fatal("password not masked")
	}
	if got, err := masked.WithStoredSecrets(base); err != nil || got.SMTP.Password != "p" {
		t.Fatalf("stored secret lost: %v", err)
	}
	masked.SMTP.Host = "evil.example.com"
	if _, err := masked.WithStoredSecrets(base); err == nil {
		t.Fatal("stored password would be sent to another server")
	}
}

func TestSMTPAttachmentsAndHiddenRecipients(t *testing.T) {
	host, port, out := fakeSMTP(t, nil, nil, "250 ok")
	s := smtpSettings(host, port)
	s.SMTP.Security, s.SMTP.Username, s.SMTP.Password = service.MailSecurityAuto, "", ""
	err := Send(t.Context(), s.MailServer, Message{
		To: []string{"Ada <a@example.org>"}, Cc: []string{"c@example.org"}, Bcc: []string{"hidden@example.org"},
		Subject: "x\r\nBcc: evil@example.org", Text: "plain", HTML: "<b>rich</b>",
		Attachments: []File{{Name: "rapor.pdf", ContentType: "application/pdf", Content: []byte("PDFDATA")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	log := <-out
	envelope, message, _ := strings.Cut(log, "DATA\r\n")
	for _, a := range []string{"a@example.org", "c@example.org", "hidden@example.org"} {
		if !strings.Contains(envelope, "RCPT TO:<"+a+">") {
			t.Errorf("%s missing from the envelope", a)
		}
	}
	if strings.Contains(message, "hidden@") || strings.Contains(message, "\nBcc:") {
		t.Fatalf("hidden recipient or injected header in the message:\n%s", message)
	}
	for _, want := range []string{"multipart/alternative", "text/html", "rapor.pdf", "UERGREFUQQ=="} {
		if !strings.Contains(message, want) {
			t.Errorf("missing %q in:\n%s", want, message)
		}
	}
}

func TestNightmailUploadsFiles(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/attachments/upload" {
			b, _ := io.ReadAll(r.Body)
			if string(b) != "PDFDATA" || r.Header.Get("X-Nightmail-Filename") != "r%C3%A4port%201.pdf" || r.Header.Get("Content-Type") != "application/pdf" {
				t.Errorf("upload: %q %v", b, r.Header)
			}
			w.WriteHeader(201)
			_, _ = io.WriteString(w, `{"id":"att_1"}`)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(202)
	}))
	defer srv.Close()
	server := service.EmailServerConfig{Provider: "nightmail", BaseURL: srv.URL, APIKey: "key", From: "Acme <at@example.com>"}.Server()
	if err := Send(t.Context(), server, Message{To: []string{"a@example.org"}, Subject: "s", Text: "t", Attachments: []File{{Name: "räport 1.pdf", ContentType: "application/pdf", Content: []byte("PDFDATA")}}}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sent["attachments"]) != "[att_1]" || sent["from"] != "at@example.com" || sent["fromName"] != "Acme" {
		t.Fatalf("send: %v", sent)
	}
}
