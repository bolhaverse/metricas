package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Space used (database, Redis, media, search) comes from the sister app numeros, which already
// measures it: METRICAS_NUMEROS_URL points at its numeros.json. It is read every 10 minutes and
// the last answer is kept in memory for the card (hidden without one); the daily summary keeps one
// size per day.

// spaceKeys are the parts the page shows, in this order; anything else in the answer is ignored.
var spaceKeys = []string{"postgresql", "redis", "media", "search"}

type spaceItem struct {
	Key   string
	Bytes int64
}

const maxSpaceBytes = 1 << 55 // ~36 PB: far above any real size, so a broken answer cannot overflow

type spaceReader struct {
	url    string
	client *http.Client
	last   atomic.Pointer[[]spaceItem]
	at     atomic.Int64 // unix seconds of that answer
}

func newSpaceReader(u string) *spaceReader {
	return &spaceReader{url: u, client: &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// items is the last good answer (nil when there has been none).
func (r *spaceReader) items() []spaceItem {
	if r == nil {
		return nil
	}
	if p := r.last.Load(); p != nil {
		return *p
	}
	return nil
}

// fresh is the last answer when it is recent enough to be recorded as the day's size.
func (r *spaceReader) fresh(now time.Time) []spaceItem {
	if r == nil || now.Sub(time.Unix(r.at.Load(), 0)) > time.Hour {
		return nil
	}
	return r.items()
}

func (r *spaceReader) read(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return err
	}
	res, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK { // 503 "collecting" right after numeros starts
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	items, err := parseSpace(body)
	if err != nil {
		return err
	}
	r.last.Store(&items)
	r.at.Store(time.Now().Unix())
	return nil
}

func parseSpace(body []byte) ([]spaceItem, error) {
	var a struct {
		Space []struct {
			Key   string `json:"key"`
			Bytes int64  `json:"bytes"`
		} `json:"space"`
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return nil, fmt.Errorf("bad answer: %v", err)
	}
	got := map[string]int64{}
	for _, s := range a.Space {
		if s.Bytes < 0 || s.Bytes > maxSpaceBytes {
			return nil, fmt.Errorf("bad size for %.40q", s.Key)
		}
		got[strings.ToLower(s.Key)] = s.Bytes
	}
	var out []spaceItem
	for _, k := range spaceKeys {
		if b, ok := got[k]; ok {
			out = append(out, spaceItem{k, b})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no known sizes in the answer")
	}
	return out, nil
}

// run reads now and every 10 minutes until ctx ends; a failed read keeps the last answer.
func (r *spaceReader) run(ctx context.Context, updated func()) {
	for {
		if err := r.read(ctx); err != nil {
			if ctx.Err() == nil {
				log.Printf("space: %v", err)
			}
		} else if updated != nil {
			updated()
		}
		t := time.NewTimer(bucketSize)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// fmtBinary writes sizes the way numeros does (1024 steps, "97,0 GB"), so both pages agree.
func fmtBinary(n int64, lang string) num {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	switch {
	case i == 0:
		return num{decimal(f, 0, lang), units[i]}
	case f >= 100:
		return num{decimal(f, 0, lang), units[i]}
	default:
		return num{decimal(f, 1, lang), units[i]}
	}
}
