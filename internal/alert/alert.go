// Package alert sends findings to stdout and, optionally, a chat webhook,
// with a per-(market, rule) cooldown so a persistent condition does not spam.
package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/ob002/hip3-oracle-watchdog/internal/watch"
)

type Sink interface {
	Send(ctx context.Context, f watch.Finding) error
}

// Stdout writes one JSON object per line, ready for jq or a log shipper.
type Stdout struct {
	W  io.Writer
	mu sync.Mutex
}

func (s *Stdout) Send(_ context.Context, f watch.Finding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.NewEncoder(s.W).Encode(f)
}

// Webhook posts {"text": ..., "content": ...}: Slack reads "text", Discord reads "content".
type Webhook struct {
	URL  string
	HTTP *http.Client
}

func (w *Webhook) Send(ctx context.Context, f watch.Finding) error {
	msg := fmt.Sprintf("[%s] %s %s: %s", f.Severity, f.Market, f.Rule, f.Detail)
	b, _ := json.Marshal(map[string]string{"text": msg, "content": msg})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := w.HTTP
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook: http %d", resp.StatusCode)
	}
	return nil
}

// Notifier fans a finding out to every sink unless the same key fired within Cooldown.
type Notifier struct {
	Sinks    []Sink
	Cooldown time.Duration

	mu   sync.Mutex
	sent map[string]time.Time
}

// Notify returns how many findings were actually delivered (not suppressed).
func (n *Notifier) Notify(ctx context.Context, fs []watch.Finding) (int, []error) {
	n.mu.Lock()
	if n.sent == nil {
		n.sent = map[string]time.Time{}
	}
	var pass []watch.Finding
	for _, f := range fs {
		if t, ok := n.sent[f.Key()]; ok && f.Time.Sub(t) < n.Cooldown {
			continue
		}
		n.sent[f.Key()] = f.Time
		pass = append(pass, f)
	}
	n.mu.Unlock()

	var errs []error
	for _, f := range pass {
		for _, s := range n.Sinks {
			if err := s.Send(ctx, f); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return len(pass), errs
}
