package mail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"testing"

	"github.com/pylon-ve/pylon/internal/config"
)

// fakeSMTP accepts one message without TLS and returns what it got.
func fakeSMTP(t *testing.T) (port int, got chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		var tx strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				say("250 fake")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				tx.WriteString(strings.TrimSpace(line) + "\n")
				say("250 ok")
			case cmd == "DATA":
				say("354 go")
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					tx.WriteString(l)
				}
				say("250 queued")
			case cmd == "QUIT":
				say("221 bye")
				got <- tx.String()
				return
			default:
				say("250 ok")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

func TestSend(t *testing.T) {
	p, got := fakeSMTP(t)
	c := config.Email{Host: "127.0.0.1", Port: p, Security: "none", From: "Pylon <pylon@example.com>"}
	err := Send(context.Background(), c, Message{To: []string{"owner@example.com"}, Subject: "Backup failed: “nightly”", Body: "Line one\nLine two"})
	if err != nil {
		t.Fatal(err)
	}
	tx := <-got
	for _, want := range []string{"MAIL FROM:<pylon@example.com>", "RCPT TO:<owner@example.com>", "Subject: =?utf-8?q?", "From: \"Pylon\" <pylon@example.com>", "Line one\r\nLine two"} {
		if !strings.Contains(tx, want) {
			t.Errorf("missing %q in:\n%s", want, tx)
		}
	}
}

func TestSendRefuses(t *testing.T) {
	ctx := context.Background()
	if err := Send(ctx, config.Email{}, Message{To: []string{"a@b.c"}}); err == nil {
		t.Error("sent without settings")
	}
	c := config.Email{Host: "127.0.0.1", Port: 1, Security: "none", From: "p@example.com", Username: "u", Password: "p"}
	if err := Send(ctx, c, Message{To: []string{"a@b.c"}}); err == nil || !strings.Contains(err.Error(), "in the clear") {
		t.Errorf("password without TLS: %v", err)
	}
	c.Username = ""
	if err := Send(ctx, c, Message{To: []string{"not an address"}}); err == nil {
		t.Error("bad address accepted")
	}
	if err := Send(ctx, c, Message{To: []string{"a@b.c"}}); err == nil || !strings.Contains(err.Error(), "can't reach") {
		t.Errorf("closed port: %v", err)
	}
}
