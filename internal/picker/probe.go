package picker

import (
	"context"
	"math"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"yggpicker/internal/catalog"
)

// Cand is a stage-A candidate with its measured RTT and score.
type Cand struct {
	catalog.Entry
	IP       net.IP
	Score    float64
	P50      float64
	P95      float64
	Jitter   float64
	LossPct  float64
	Received int
	Sent     int
}

type stats struct {
	sent int
	rtts []float64
}

func (s stats) received() int { return len(s.rtts) }

func (s stats) lossPct() float64 {
	if s.sent == 0 {
		return 100
	}
	return 100 * float64(s.sent-len(s.rtts)) / float64(s.sent)
}

// score mirrors yggmail-ng/picker.rs: median + jitter + p95 spread + loss.
// Lower is better; +Inf means the candidate failed.
func (s stats) score(maxLoss float64) float64 {
	if len(s.rtts) < 3 {
		return math.Inf(1)
	}
	r := append([]float64(nil), s.rtts...)
	sort.Float64s(r)
	p50, ok50 := percentile(r, 0.50)
	p95, ok95 := percentile(r, 0.95)
	if !ok50 || !ok95 {
		return math.Inf(1)
	}
	if s.lossPct() > maxLoss {
		return math.Inf(1)
	}
	jitter := 0.0
	if len(r) >= 2 {
		for i := 1; i < len(r); i++ {
			jitter += math.Abs(r[i] - r[i-1])
		}
		jitter /= float64(len(r) - 1)
	}
	return p50 + 2*jitter + 0.5*(p95-p50) + 10*s.lossPct()
}

func percentile(sorted []float64, q float64) (float64, bool) {
	n := len(sorted)
	if n == 0 {
		return 0, false
	}
	k := float64(n-1) * q
	f := int(math.Floor(k))
	c := f + 1
	if c >= n {
		c = n - 1
	}
	return sorted[f] + (sorted[c]-sorted[f])*(k-float64(f)), true
}

func tcpProbe(ctx context.Context, addr string, count int, timeout time.Duration) stats {
	st := stats{sent: count, rtts: make([]float64, 0, count)}
	dialer := net.Dialer{Timeout: timeout}
	for i := 0; i < count; i++ {
		start := time.Now()
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = conn.Close()
			st.rtts = append(st.rtts, float64(time.Since(start))/float64(time.Millisecond))
		}
		if i+1 < count {
			select {
			case <-ctx.Done():
				return st
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	return st
}

func (p *Picker) StageA(ctx context.Context, entries []catalog.Entry) []Cand {
	if len(entries) == 0 {
		return nil
	}
	var (
		mu    sync.Mutex
		out   []Cand
		done  atomic.Int64
		total = len(entries)
	)
	sem := make(chan struct{}, p.cfg.AWorkers)
	var wg sync.WaitGroup

	for _, e := range entries {
		e := e
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			c, ok := p.probeOne(ctx, e)
			if ok {
				mu.Lock()
				out = append(out, c)
				mu.Unlock()
			}
			n := done.Add(1)
			if n%25 == 0 || int(n) == total {
				mu.Lock()
				usable := len(out)
				mu.Unlock()
				p.logf("stage A: %d/%d probed, %d usable", n, total, usable)
			}
		}()
	}
	wg.Wait()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].URI < out[j].URI
		}
		return out[i].Score < out[j].Score
	})
	if len(out) > p.cfg.ATop {
		out = out[:p.cfg.ATop]
	}
	return out
}

func (p *Picker) probeOne(parent context.Context, e catalog.Entry) (Cand, bool) {
	// Each dial has its own ATimeout. Do not put a single short deadline around
	// all five probes: that would cancel the candidate after the first dial.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	ip, err := resolveIP(ctx, e.Host, e.Port)
	if err != nil {
		p.debugf("stage A: skip %s: %v", e.URI, err)
		return Cand{}, false
	}
	if !IsPublic(ip) {
		p.debugf("stage A: skip %s: non-public address %s", e.URI, ip)
		return Cand{}, false
	}
	addr := net.JoinHostPort(ip.String(), e.Port)
	st := tcpProbe(ctx, addr, p.cfg.AProbes, p.cfg.ATimeout.Duration)
	sc := st.score(p.cfg.MaxLossPct)
	if math.IsInf(sc, 1) {
		p.debugf("stage A: skip %s: %d/%d probes, loss %.0f%%",
			e.URI, st.received(), st.sent, st.lossPct())
		return Cand{}, false
	}
	sorted := append([]float64(nil), st.rtts...)
	sort.Float64s(sorted)
	p50, _ := percentile(sorted, 0.50)
	p95, _ := percentile(sorted, 0.95)
	jitter := 0.0
	for i := 1; i < len(sorted); i++ {
		jitter += math.Abs(sorted[i] - sorted[i-1])
	}
	if len(sorted) > 1 {
		jitter /= float64(len(sorted) - 1)
	}
	return Cand{
		Entry:    e,
		IP:       ip,
		Score:    sc,
		P50:      p50,
		P95:      p95,
		Jitter:   jitter,
		LossPct:  st.lossPct(),
		Received: st.received(),
		Sent:     st.sent,
	}, true
}
