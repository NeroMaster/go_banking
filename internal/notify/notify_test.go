package notify

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"
)

func TestEmailLogsWithoutSMTP(t *testing.T) {
	var buf bytes.Buffer
	n := NewEmail(log.New(&buf, "", 0), SMTPConfig{})
	err := n.Notify(context.Background(), Notification{
		AccountHolder: "John Doe",
		Subject:       "Transfer completed",
		Body:          "Transaction 54321 completed.",
		Success:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "John Doe") || !strings.Contains(got, "Transfer completed") {
		t.Fatalf("log = %q", got)
	}
}

func TestAsyncNotifierDelivers(t *testing.T) {
	got := make(chan Notification, 1)
	base := Func(func(ctx context.Context, n Notification) error {
		got <- n
		return nil
	})
	async := NewAsync(base, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	async.Start(ctx)

	if err := async.Notify(context.Background(), Notification{Subject: "Transfer failed", Success: false}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n.Subject != "Transfer failed" || n.Success {
			t.Fatalf("notification = %+v", n)
		}
	case <-time.After(time.Second):
		t.Fatal("notification was not delivered")
	}
}
