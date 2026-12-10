// Package mail sends Pylon's email (alerts, invites, the test email) through
// the SMTP server set in Settings → Email.
package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/pylon-ve/pylon/internal/config"
)

const timeout = 30 * time.Second

// Message is a plain-text email.
type Message struct {
	To      []string
	Subject string
	Body    string
}

// CheckAddress: a single address, as typed in Settings.
func CheckAddress(a string) error {
	p, err := mail.ParseAddress(strings.TrimSpace(a))
	if err != nil || p.Name != "" && !strings.Contains(a, "<") {
		return fmt.Errorf("%q isn't an email address", a)
	}
	return nil
}

func port(c config.Email) int {
	if c.Port > 0 {
		return c.Port
	}
	switch c.Security {
	case "tls":
		return 465
	case "none":
		return 25
	}
	return 587
}

// Send delivers m with the settings in c.
func Send(ctx context.Context, c config.Email, m Message) error {
	if !c.Configured() {
		return errors.New("email isn't set up (Settings → Email)")
	}
	from, err := mail.ParseAddress(c.From)
	if err != nil {
		return fmt.Errorf("the From address %q isn't an email address", c.From)
	}
	var to []string
	for _, a := range m.To {
		p, err := mail.ParseAddress(strings.TrimSpace(a))
		if err != nil {
			return fmt.Errorf("%q isn't an email address", a)
		}
		to = append(to, p.Address)
	}
	if len(to) == 0 {
		return errors.New("no one to send it to")
	}
	if c.Username != "" && c.Security == "none" {
		return errors.New("signing in to the mail server needs STARTTLS or TLS, so the password isn't sent in the clear")
	}

	addr := net.JoinHostPort(c.Host, strconv.Itoa(port(c)))
	tlsCfg := &tls.Config{ServerName: c.Host, InsecureSkipVerify: c.SkipVerify, MinVersion: tls.VersionTLS12} //nolint:gosec // an admin's choice for a local relay
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d := &net.Dialer{}
	var conn net.Conn
	if c.Security == "tls" {
		conn, err = (&tls.Dialer{NetDialer: d, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("can't reach the mail server %s: %w", addr, err)
	}
	dl, _ := ctx.Deadline()
	_ = conn.SetDeadline(dl)
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("mail server %s: %w", addr, err)
	}
	defer cl.Close()
	if c.Security == "" || c.Security == "starttls" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return fmt.Errorf("the mail server %s doesn't offer STARTTLS; choose TLS or none", addr)
		}
		if err := cl.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("STARTTLS with %s: %w", addr, err)
		}
	}
	if c.Username != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return fmt.Errorf("the mail server refused the user name or password: %w", err)
		}
	}
	if err := cl.Mail(from.Address); err != nil {
		return fmt.Errorf("the mail server refused the From address: %w", err)
	}
	for _, a := range to {
		if err := cl.Rcpt(a); err != nil {
			return fmt.Errorf("the mail server refused %s: %w", a, err)
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(build(from, to, m)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the mail server didn't accept the message: %w", err)
	}
	return cl.Quit()
}

func build(from *mail.Address, to []string, m Message) []byte {
	var b bytes.Buffer
	host := "pylon"
	if i := strings.LastIndex(from.Address, "@"); i >= 0 {
		host = from.Address[i+1:]
	}
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from.String())
	h("To", strings.Join(to, ", "))
	h("Subject", mime.QEncoding.Encode("utf-8", m.Subject))
	h("Date", time.Now().Format(time.RFC1123Z))
	h("Message-ID", fmt.Sprintf("<%d.pylon@%s>", time.Now().UnixNano(), host))
	h("MIME-Version", "1.0")
	h("Content-Type", "text/plain; charset=utf-8")
	h("Content-Transfer-Encoding", "quoted-printable")
	h("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(strings.ReplaceAll(m.Body, "\n", "\r\n")))
	_ = qp.Close()
	return b.Bytes()
}
