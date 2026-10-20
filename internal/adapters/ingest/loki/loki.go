package loki

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"tailfix/internal/domain"
)

type Config struct {
	URL          string
	Query        string
	PollInterval time.Duration
}

type lokiResponse struct {
	Data lokiData `json:"data"`
}

type lokiData struct {
	Result []lokiStream `json:"result"`
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

type Source struct {
	cfg    Config
	client *http.Client
}

func New(cfg Config) *Source {
	return &Source{cfg: cfg, client: &http.Client{Timeout: 10 * time.Second}}
}

func (s *Source) Events(ctx context.Context) (<-chan domain.LogEvent, error) {
	ch := make(chan domain.LogEvent, 100)
	go s.poll(ctx, ch)
	return ch, nil
}

func (s *Source) poll(ctx context.Context, ch chan<- domain.LogEvent) {
	defer close(ch)
	lastNs := time.Now().UnixNano()
	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			endNs := now.UnixNano()
			events, err := s.fetch(ctx, lastNs, endNs)
			if err != nil {
				continue
			}
			for _, e := range events {
				select {
				case ch <- e:
				case <-ctx.Done():
					return
				}
			}
			lastNs = endNs + 1
		}
	}
}

func (s *Source) fetch(ctx context.Context, startNs, endNs int64) ([]domain.LogEvent, error) {
	u, err := url.Parse(s.cfg.URL + "/loki/api/v1/query_range")
	if err != nil {
		return nil, fmt.Errorf("parse loki url: %w", err)
	}
	q := u.Query()
	q.Set("query", s.cfg.Query)
	q.Set("start", strconv.FormatInt(startNs, 10))
	q.Set("end", strconv.FormatInt(endNs, 10))
	q.Set("direction", "forward")
	q.Set("limit", "500")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("loki request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loki returned %d", resp.StatusCode)
	}

	var lr lokiResponse
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return nil, fmt.Errorf("decode loki response: %w", err)
	}
	return toEvents(lr), nil
}

func toEvents(lr lokiResponse) []domain.LogEvent {
	var events []domain.LogEvent
	for _, stream := range lr.Data.Result {
		svc := stream.Stream["service"]
		if svc == "" {
			svc = stream.Stream["app"]
		}
		if svc == "" {
			svc = "unknown"
		}
		lvl := stream.Stream["level"]
		if lvl == "" {
			lvl = "info"
		}
		for _, v := range stream.Values {
			if len(v) < 2 {
				continue
			}
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			events = append(events, domain.LogEvent{
				Timestamp: time.Unix(0, ns),
				Level:     lvl,
				Service:   svc,
				Message:   v[1],
				Labels:    stream.Stream,
			})
		}
	}
	return events
}
