package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/checkerstatus"
)

// CheckerStatus reads every limit checker pod's counts.
type CheckerStatus interface {
	Read(ctx context.Context) (CheckerReport, error)
}

// CheckerPod is one pod's answer: its status, or why it could not be read.
type CheckerPod struct {
	Address string `json:"address"`
	// Status is null when the pod did not answer; Error says why.
	Status *checkerstatus.Status `json:"status"`
	Error  string                `json:"error,omitempty"`
}

// CheckerTotals adds up the pods that answered.
type CheckerTotals struct {
	Checks   int64            `json:"checks"`
	Refusals int64            `json:"refusals"`
	FailOpen map[string]int64 `json:"failOpen"`
	// Since is the earliest start among the pods that answered: the counts
	// cover no more than the time since then.
	Since *time.Time `json:"since"`
}

// CheckerReport is GET /api/limits/checkers' answer.
type CheckerReport struct {
	Pods   []CheckerPod  `json:"pods"`
	Totals CheckerTotals `json:"totals"`
}

// checkerTimeout bounds one pod's answer.
const checkerTimeout = 3 * time.Second

// maxStatusBody caps one pod's answer; a status is a few hundred bytes.
const maxStatusBody = 64 << 10

// DNSCheckers finds the checker pods by a headless Service's DNS name and
// asks each for its status on Port.
type DNSCheckers struct {
	Host string // the headless Service's name, e.g. x-limit-checker-pods.ns.svc
	Port string
	// Resolve looks up Host; net.DefaultResolver.LookupHost when nil.
	Resolve func(ctx context.Context, host string) ([]string, error)
	HTTP    *http.Client
}

// NewDNSCheckers parses hostPort (LLM_LIMIT_CHECKER_STATUS, host:port).
func NewDNSCheckers(hostPort string) (*DNSCheckers, error) {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("checker status address %q: want host:port", hostPort)
	}
	return &DNSCheckers{Host: host, Port: port, HTTP: &http.Client{Timeout: checkerTimeout}}, nil
}

// Read asks every pod at once. A pod that does not answer is listed with
// its error; only a failed lookup of Host fails the read.
func (d *DNSCheckers) Read(ctx context.Context) (CheckerReport, error) {
	resolve := d.Resolve
	if resolve == nil {
		resolve = net.DefaultResolver.LookupHost
	}
	addrs, err := resolve(ctx, d.Host)
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		// No ready pod: a headless Service with no endpoints has no record.
		addrs, err = nil, nil
	}
	if err != nil {
		return CheckerReport{}, fmt.Errorf("looking up the checker pods: %w", err)
	}
	sort.Strings(addrs)
	pods := make([]CheckerPod, len(addrs))
	var wg sync.WaitGroup
	for i, a := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pods[i] = d.readPod(ctx, a)
		}()
	}
	wg.Wait()
	return report(pods), nil
}

func (d *DNSCheckers) readPod(ctx context.Context, addr string) CheckerPod {
	pod := CheckerPod{Address: addr}
	ctx, cancel := context.WithTimeout(ctx, checkerTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(addr, d.Port)+checkerstatus.Path, nil)
	if err != nil {
		pod.Error = err.Error()
		return pod
	}
	resp, err := d.HTTP.Do(req)
	if err != nil {
		pod.Error = "no answer"
		return pod
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		pod.Error = fmt.Sprintf("answered %d", resp.StatusCode)
		return pod
	}
	var st checkerstatus.Status
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxStatusBody)).Decode(&st); err != nil {
		pod.Error = "unreadable answer"
		return pod
	}
	pod.Status = &st
	return pod
}

// report adds up the pods that answered.
func report(pods []CheckerPod) CheckerReport {
	r := CheckerReport{Pods: pods, Totals: CheckerTotals{FailOpen: map[string]int64{}}}
	if r.Pods == nil {
		r.Pods = []CheckerPod{}
	}
	for _, p := range pods {
		if p.Status == nil {
			continue
		}
		r.Totals.Checks += p.Status.Checks
		r.Totals.Refusals += p.Status.Refusals
		for k, v := range p.Status.FailOpen {
			r.Totals.FailOpen[k] += v
		}
		if s := p.Status.StartedAt; r.Totals.Since == nil || s.Before(*r.Totals.Since) {
			r.Totals.Since = &s
		}
	}
	return r
}

// WithCheckers serves GET /api/limits/checkers from c.
func (h *Handler) WithCheckers(c CheckerStatus) *Handler {
	h.checkers = c
	return h
}

// checkerStatus answers every checker pod's counts and their totals.
func (h *Handler) checkerStatus(w http.ResponseWriter, r *http.Request) {
	if h.checkers == nil {
		http.Error(w, "checker status is not configured", http.StatusNotFound)
		return
	}
	rep, err := h.checkers.Read(r.Context())
	if err != nil {
		h.logger.Error("reading checker status failed", "error", err)
		http.Error(w, "checker status unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
