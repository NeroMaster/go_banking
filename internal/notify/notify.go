// Package notify delivers transfer results. The default implementation writes
// an email-shaped message to the log and, when SMTP is configured and the
// account has an email, sends that message.
package notify

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/smtp"
	"os"
)

// Notification is one message about a finished transfer.
type Notification struct {
	Email         string
	AccountHolder string
	Subject       string
	Body          string
	Success       bool
}

// Notifier delivers a notification.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// Func adapts a function to Notifier.
type Func func(ctx context.Context, n Notification) error

func (f Func) Notify(ctx context.Context, n Notification) error { return f(ctx, n) }

// SMTPConfig holds optional SMTP settings. An empty Host disables sending.
type SMTPConfig struct {
	Host     string
	Port     string
	Username string
	Password string
	From     string
}

// SMTPConfigFromEnv reads SMTP_HOST, SMTP_PORT, SMTP_USERNAME, SMTP_PASSWORD, and SMTP_FROM.
func SMTPConfigFromEnv() SMTPConfig {
	port := os.Getenv("SMTP_PORT")
	if port == "" {
		port = "587"
	}
	return SMTPConfig{
		Host:     os.Getenv("SMTP_HOST"),
		Port:     port,
		Username: os.Getenv("SMTP_USERNAME"),
		Password: os.Getenv("SMTP_PASSWORD"),
		From:     os.Getenv("SMTP_FROM"),
	}
}

// Email logs every notification and optionally sends it over SMTP.
type Email struct {
	log *log.Logger
	cfg SMTPConfig
}

func NewEmail(logger *log.Logger, cfg SMTPConfig) *Email {
	if logger == nil {
		logger = log.Default()
	}
	return &Email{log: logger, cfg: cfg}
}

func (e *Email) Notify(ctx context.Context, n Notification) error {
	to := n.Email
	if to == "" {
		to = n.AccountHolder
	}
	e.log.Printf("email to=%q subject=%q success=%v body=%s", to, n.Subject, n.Success, n.Body)
	if e.cfg.Host == "" || n.Email == "" || e.cfg.From == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	msg := []byte(fmt.Sprintf("To: %s\r\nFrom: %s\r\nSubject: %s\r\n\r\n%s\r\n", n.Email, e.cfg.From, n.Subject, n.Body))
	var auth smtp.Auth
	if e.cfg.Username != "" {
		auth = smtp.PlainAuth("", e.cfg.Username, e.cfg.Password, e.cfg.Host)
	}
	return smtp.SendMail(net.JoinHostPort(e.cfg.Host, e.cfg.Port), auth, e.cfg.From, []string{n.Email}, msg)
}

// Async queues notifications and delivers them on a background goroutine
// so transfer processing does not wait on logging or SMTP.
type Async struct {
	base Notifier
	ch   chan Notification
	log  *log.Logger
}

func NewAsync(base Notifier, buffer int) *Async {
	if buffer < 1 {
		buffer = 1
	}
	return &Async{base: base, ch: make(chan Notification, buffer), log: log.Default()}
}

// Start launches the delivery goroutine. It returns when ctx is cancelled.
func (a *Async) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case n := <-a.ch:
				if err := a.base.Notify(context.Background(), n); err != nil {
					a.log.Printf("notification: %v", err)
				}
			}
		}
	}()
}

// Notify enqueues n. If the queue is full, it delivers inline so the message is not dropped.
func (a *Async) Notify(ctx context.Context, n Notification) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case a.ch <- n:
		return nil
	default:
		return a.base.Notify(ctx, n)
	}
}
