package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
)

// LimitsKey is the limits ConfigMap's one data key (contract P9), the same
// as the key manager's limits.LimitsKey: the limits.Set as JSON.
const LimitsKey = "limits.json"

// Waits before listing again: retryMin after a watch that ended normally,
// and after a failed list or watch a wait that starts at retryMin and
// doubles with each failure in a row up to retryMax.
const (
	retryMin = time.Second
	retryMax = 30 * time.Second
)

// errNotLoaded is Current's answer before the ConfigMap has been read once
// with a good Set.
var errNotLoaded = errors.New("limits: not read yet")

// Limits is a check.Limits that watches one ConfigMap (the chart's
// `<fullname>-limits`) and serves the last good Set from memory, so a change
// applies without a restart and no check waits on the API server. A missing
// ConfigMap or key is an empty Set. A limits.json that does not decode keeps
// the last good Set and makes the next Current answer the decode error once,
// so that check fails open and is logged; before any good read every
// Current answers an error. Run does the watching.
//
// It lists and watches with a field selector on metadata.name, so it needs
// only get, list and watch on that one ConfigMap.
type Limits struct {
	c         client.WithWatch
	namespace string
	name      string

	mu      sync.Mutex
	set     limits.Set
	loaded  bool   // set holds a good read
	pending error  // a bad read not yet answered
	lastRV  string // resourceVersion of the last object applied
}

// NewLimits returns a Limits for the ConfigMap namespace/name. It serves
// nothing until Run has read the ConfigMap.
func NewLimits(c client.WithWatch, namespace, name string) *Limits {
	return &Limits{c: c, namespace: namespace, name: name}
}

// Current implements check.Limits.
func (l *Limits) Current(context.Context) (limits.Set, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.pending; err != nil {
		l.pending = nil
		return limits.Set{}, err
	}
	if !l.loaded {
		return limits.Set{}, errNotLoaded
	}
	return l.set, nil
}

// Run lists the ConfigMap, then watches it from that list, and lists again
// whenever the watch ends or fails, until ctx is done. The last good Set is
// served meanwhile. A failure is logged once and retried after a capped
// exponential backoff (retryMin doubling to retryMax), which a watch that
// ends normally resets.
func (l *Limits) Run(ctx context.Context) {
	backoff := retryMin
	for ctx.Err() == nil {
		wait := retryMin
		if err := l.listAndWatch(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			wait = backoff
			backoff = min(2*backoff, retryMax)
			slog.Default().Warn("limits watch failed; retrying", "namespace", l.namespace, "name", l.name, "retry_in", wait.String(), "error", err)
		} else {
			backoff = retryMin
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
	}
}

func (l *Limits) selector() []client.ListOption {
	return []client.ListOption{client.InNamespace(l.namespace), client.MatchingFields{"metadata.name": l.name}}
}

// listAndWatch reads the ConfigMap, starts a watch from that read, applies
// the read, then applies each event until the watch ends. The read is
// applied once the watch is open, so a served Set is always being watched.
func (l *Limits) listAndWatch(ctx context.Context) error {
	var list corev1.ConfigMapList
	if err := l.c.List(ctx, &list, l.selector()...); err != nil {
		return fmt.Errorf("listing ConfigMap %s/%s: %w", l.namespace, l.name, err)
	}
	var found *corev1.ConfigMap
	for i := range list.Items {
		if list.Items[i].Name == l.name {
			found = &list.Items[i]
		}
	}

	opts := append(l.selector(), &client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: list.ResourceVersion}})
	w, err := l.c.Watch(ctx, &corev1.ConfigMapList{}, opts...)
	l.apply(found)
	if err != nil {
		return fmt.Errorf("watching ConfigMap %s/%s: %w", l.namespace, l.name, err)
	}
	defer w.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.ResultChan():
			if !ok {
				return nil // the server ended the watch; list again
			}
			switch ev.Type {
			case watch.Added, watch.Modified:
				if cm, ok := ev.Object.(*corev1.ConfigMap); ok && cm.Name == l.name {
					l.apply(cm)
				}
			case watch.Deleted:
				if cm, ok := ev.Object.(*corev1.ConfigMap); ok && cm.Name == l.name {
					l.apply(nil)
				}
			case watch.Error:
				return fmt.Errorf("watching ConfigMap %s/%s: %w", l.namespace, l.name, statusError(ev.Object))
			}
		}
	}
}

// apply decodes cm (nil when there is none) into the served Set. A Set that
// does not decode leaves the served one as it is and is answered once as an
// error; the same object is not decoded twice, so a list after a watch ends
// does not answer that error again.
func (l *Limits) apply(cm *corev1.ConfigMap) {
	var (
		rv  string
		raw string
	)
	if cm != nil {
		rv, raw = cm.ResourceVersion, cm.Data[LimitsKey]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if cm != nil && rv != "" && rv == l.lastRV {
		return
	}
	l.lastRV = rv

	var set limits.Set
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &set); err != nil {
			l.pending = fmt.Errorf("limits: decoding %s in %s/%s: %w", LimitsKey, l.namespace, l.name, err)
			return
		}
	}
	l.set, l.loaded, l.pending = set, true, nil
}

func statusError(obj any) error {
	if s, ok := obj.(*metav1.Status); ok {
		return fmt.Errorf("%s (%d)", s.Reason, s.Code)
	}
	return errors.New("watch error")
}
