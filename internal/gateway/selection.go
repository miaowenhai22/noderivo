package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type Candidate struct {
	TargetID   string `json:"target_id,omitempty"`
	Weight     int    `json:"weight,omitempty"`
	Load       int    `json:"load,omitempty"`
	PeerMS     int    `json:"peer_ms,omitempty"`
	Cross      bool   `json:"cross,omitempty"`
	ManualOnly bool   `json:"manual_only,omitempty"`

	ID       string `json:"id"`
	Region   string `json:"region"`
	Origin   string `json:"origin"`
	Priority int    `json:"priority"`
}

type Measurement struct {
	ID     string `json:"id"`
	RTT    int    `json:"rtt_ms"`
	Jitter int    `json:"jitter_ms"`
	Score  int    `json:"cost"`
	State  string `json:"state"`
}
type Decision struct {
	Selected     string        `json:"selected"`
	Reason       string        `json:"reason"`
	Measurements []Measurement `json:"measurements"`
}

func (s *Selector) Explain() Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.last
	d.Measurements = slices.Clone(d.Measurements)
	return d
}

type history struct {
	failures int
	until    time.Time
}
type selectionFlight struct {
	mode string
	list []Candidate
	done chan struct{}
	id   string
	err  error
}
type Selector struct {
	failed  map[string]time.Time
	last    Decision
	flight  *selectionFlight
	mu      sync.Mutex
	current string
	since   time.Time
	recent  map[string]history
}

// ReportDialFailure only affects future sessions. An Agent target error or
// a request cancellation must never be reported as a Gateway failure.
func (s *Selector) ReportDialFailure(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[string]time.Time{}
	}
	if len(s.failed) < 64 {
		s.failed[id] = time.Now()
	}
}

// Pick probes public endpoints without credentials. Explicit lists preserve
// failover order. Automatic routing has a stability window and hysteresis.
func (s *Selector) Pick(ctx context.Context, mode string, list []Candidate) (string, error) {
	if len(list) > 64 {
		return "", errors.New("too many gateways")
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s.mu.Lock()
		f := s.flight
		if f == nil {
			f = &selectionFlight{mode: mode, list: slices.Clone(list), done: make(chan struct{})}
			s.flight = f
			s.mu.Unlock()
			f.id, f.err = s.pick(ctx, mode, list)
			s.mu.Lock()
			s.flight = nil
			close(f.done)
			s.mu.Unlock()
			return f.id, f.err
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-f.done:
			// A canceled leader must not invalidate another caller's session.
			if errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded) {
				continue
			}
			if f.mode == mode && slices.Equal(f.list, list) && (f.list == nil) == (list == nil) {
				return f.id, f.err
			}
		}
	}
}
func (s *Selector) pick(ctx context.Context, mode string, list []Candidate) (string, error) {
	d := Decision{Reason: "unavailable"}
	defer func() { s.mu.Lock(); s.last = d; s.mu.Unlock() }()
	if mode == "auto" && list != nil && len(list) == 0 {
		d.Reason = "controller"
		s.current = ""
		s.recent = nil
		return "", nil
	}
	allowed := strings.Split(mode, ",")
	type result struct {
		m     Measurement
		id    string
		score time.Duration
		ok    bool
	}
	ch := make(chan result, len(list))
	now := time.Now()
	next := make(map[string]history)
	s.mu.Lock()
	failures := s.failed
	s.failed = nil
	s.mu.Unlock()
	// Match the cold connection cost of a new data tunnel. Reuse within
	// one sample pair only. Keeping an idle socket across rounds can hide a
	// broken listener and incorrectly rank a distant Gateway as local.
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConns: 64, IdleConnTimeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 2500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	pending := 0
	for _, g := range list {
		rank := slices.Index(allowed, g.ID)
		if mode == "auto" && g.ManualOnly || mode != "auto" && rank < 0 {
			continue
		}
		if _, err := Endpoint(g.Origin, "/healthz"); err != nil || !ValidID.MatchString(g.ID) {
			continue
		}
		h := s.recent[g.ID]
		if last, failed := failures[g.ID]; failed && now.Sub(last) < time.Minute {
			h.failures = min(5, h.failures+1)
			h.until = last.Add(time.Second << h.failures)
		}
		next[g.ID] = h
		if now.Before(h.until) {
			d.Measurements = append(d.Measurements, Measurement{ID: g.ID, State: "backoff"})
			continue
		}
		pending++
		go func() {
			probe, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			m := Measurement{ID: g.ID, State: "unreachable"}
			var samples [2]int
			for i := range samples {
				start := time.Now()
				req, _ := http.NewRequestWithContext(probe, "GET", strings.TrimSuffix(g.Origin, "/")+"/healthz", nil)
				resp, err := client.Do(req)
				ok := err == nil && resp.StatusCode == 200
				if err == nil {
					resp.Body.Close()
				}
				if !ok {
					ch <- result{id: g.ID, m: m}
					return
				}
				samples[i] = int(time.Since(start).Milliseconds())
			}
			m.State = "healthy"
			m.RTT = (samples[0] + samples[1] + 1) / 2
			m.Jitter = max(samples[0], samples[1]) - min(samples[0], samples[1])
			weight := g.Weight
			if weight <= 0 {
				weight = 100
			}
			// All terms are expressed as equivalent milliseconds of route cost.
			m.Score = m.RTT + g.PeerMS + m.Jitter/2 + g.Priority*10 + h.failures*100 + g.Load*100/weight
			if g.Cross {
				m.Score += 5
			}
			score := time.Duration(m.Score) * time.Millisecond
			if mode != "auto" {
				score = time.Duration(rank) * time.Second
			}
			ch <- result{m, g.ID, score, true}
		}()
	}
	var best, current result
	for range pending {
		r := <-ch
		d.Measurements = append(d.Measurements, r.m)
		h := next[r.id]
		if !r.ok {
			h.failures = min(h.failures+1, 5)
			h.until = time.Now().Add(time.Second << h.failures)
			next[r.id] = h
			continue
		}
		next[r.id] = history{failures: max(0, h.failures-1)}
		if r.id == s.current {
			current = r
		}
		if !best.ok || r.score < best.score || r.score == best.score && r.id < best.id {
			best = r
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.recent = next
	if !best.ok {
		return "", errors.New("no reachable authorized gateway")
	}
	d.Reason = "lowest_cost"
	if mode != "auto" {
		d.Reason = "manual_order"
	}
	if mode == "auto" && current.ok && (now.Sub(s.since) < time.Minute || best.score+25*time.Millisecond >= current.score) {
		d.Selected = current.id
		d.Reason = "stable"
		return current.id, nil
	}
	if s.current != best.id {
		s.since = now
		s.current = best.id
	}
	d.Selected = best.id
	return best.id, nil
}
