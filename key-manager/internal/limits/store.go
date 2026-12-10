// Package limits is the key manager's side of spend limits: the store that
// keeps them (contract P9) and the API that reads and sets them (P8).
package limits

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// LimitsKey is the limits ConfigMap's one data key (contract P9): the
// limits.Set as JSON.
const LimitsKey = "limits.json"

// Store keeps every stored limit. Its production implementation is
// ConfigMapStore.
type Store interface {
	// Load returns every stored limit; nothing stored is an empty Set.
	Load(ctx context.Context) (sharedlimits.Set, error)
	// Put stores e, replacing the entry of the same kind and key.
	Put(ctx context.Context, e sharedlimits.Entry) error
	// Delete removes the entry of kind and key; an absent entry is no error.
	// key is "" for the default.
	Delete(ctx context.Context, kind sharedlimits.Kind, key string) error
	// DeleteGroup removes, in one write, every group entry whose key is
	// group or normalises to group in form, so an entry stored in another
	// spelling (before a change of the groups claim form) is removed too.
	// group should already be in form's normal form; nothing found is no
	// error.
	DeleteGroup(ctx context.Context, group string, form oidc.GroupForm) error
}

// ConfigMapStore is a Store over one ConfigMap (the chart's
// `<fullname>-limits`). A missing ConfigMap or key is an empty Set. Each
// write reads the ConfigMap, changes one entry and updates it with the
// resourceVersion read, retrying on a conflict; an unparseable document is
// an error and is never overwritten. Load reads the ConfigMap every time.
type ConfigMapStore struct {
	c         client.Client
	namespace string
	name      string

	// writeMu is held around each read, change and update, so this
	// process's writes never conflict with each other.
	writeMu sync.Mutex
}

var _ Store = (*ConfigMapStore)(nil)

// NewConfigMapStore returns a ConfigMapStore for the ConfigMap
// namespace/name. c should read the API server directly (not a cache), so a
// write is read back at once.
func NewConfigMapStore(c client.Client, namespace, name string) *ConfigMapStore {
	return &ConfigMapStore{c: c, namespace: namespace, name: name}
}

// Load implements Store.
func (s *ConfigMapStore) Load(ctx context.Context) (sharedlimits.Set, error) {
	_, set, err := s.read(ctx)
	return set, err
}

// Put implements Store.
func (s *ConfigMapStore) Put(ctx context.Context, e sharedlimits.Entry) error {
	if err := checkKey(e.Kind, e.Key); err != nil {
		return err
	}
	return s.write(ctx, func(set *sharedlimits.Set) bool {
		switch e.Kind {
		case sharedlimits.KindDefault:
			d := e
			set.Default = &d
		case sharedlimits.KindGroup:
			if set.Groups == nil {
				set.Groups = map[string]sharedlimits.Entry{}
			}
			set.Groups[e.Key] = e
		case sharedlimits.KindPerson:
			if set.People == nil {
				set.People = map[string]sharedlimits.Entry{}
			}
			set.People[e.Key] = e
		}
		return true
	})
}

// Delete implements Store.
func (s *ConfigMapStore) Delete(ctx context.Context, kind sharedlimits.Kind, key string) error {
	if err := checkKey(kind, key); err != nil {
		return err
	}
	return s.write(ctx, func(set *sharedlimits.Set) bool {
		switch kind {
		case sharedlimits.KindDefault:
			if set.Default == nil {
				return false
			}
			set.Default = nil
		case sharedlimits.KindGroup:
			if _, ok := set.Groups[key]; !ok {
				return false
			}
			delete(set.Groups, key)
		case sharedlimits.KindPerson:
			if _, ok := set.People[key]; !ok {
				return false
			}
			delete(set.People, key)
		}
		return true
	})
}

// DeleteGroup implements Store.
func (s *ConfigMapStore) DeleteGroup(ctx context.Context, group string, form oidc.GroupForm) error {
	if err := checkKey(sharedlimits.KindGroup, group); err != nil {
		return err
	}
	return s.write(ctx, func(set *sharedlimits.Set) bool {
		changed := false
		for key := range set.Groups {
			if key == group || form.Normalize(key) == group {
				delete(set.Groups, key)
				changed = true
			}
		}
		return changed
	})
}

// checkKey refuses an unknown kind, a person or group with no key, and a
// default with one.
func checkKey(kind sharedlimits.Kind, key string) error {
	switch kind {
	case sharedlimits.KindDefault:
		if key != "" {
			return fmt.Errorf("limits store: a default limit has no key, got %q", key)
		}
	case sharedlimits.KindGroup, sharedlimits.KindPerson:
		if key == "" {
			return fmt.Errorf("limits store: a %s limit needs a key", kind)
		}
	default:
		return fmt.Errorf("limits store: unknown kind %q", kind)
	}
	return nil
}

// write applies change to the stored Set and stores the result, retrying on
// a fresh read when another writer got there first. change reports whether
// it changed anything; when it did not, nothing is written (and a missing
// ConfigMap is not created).
func (s *ConfigMapStore) write(ctx context.Context, change func(*sharedlimits.Set) bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := retry.OnError(retry.DefaultRetry, retriable, func() error {
		cm, set, err := s.read(ctx)
		if err != nil {
			return err
		}
		if !change(&set) {
			return nil
		}
		data, err := json.Marshal(set)
		if err != nil {
			return fmt.Errorf("limits store: encoding %s: %w", LimitsKey, err)
		}
		if cm == nil {
			cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: s.name, Namespace: s.namespace}}
			cm.Data = map[string]string{LimitsKey: string(data)}
			return s.c.Create(ctx, cm)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[LimitsKey] = string(data)
		return s.c.Update(ctx, cm)
	})
	if err != nil {
		return fmt.Errorf("limits store: writing %s/%s: %w", s.namespace, s.name, err)
	}
	return nil
}

// read gets the ConfigMap and decodes its Set. A missing ConfigMap is
// (nil, empty Set, nil); a missing or empty key is an empty Set.
func (s *ConfigMapStore) read(ctx context.Context) (*corev1.ConfigMap, sharedlimits.Set, error) {
	var cm corev1.ConfigMap
	err := s.c.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
	if apierrors.IsNotFound(err) {
		return nil, sharedlimits.Set{}, nil
	}
	if err != nil {
		return nil, sharedlimits.Set{}, fmt.Errorf("limits store: reading %s/%s: %w", s.namespace, s.name, err)
	}
	var set sharedlimits.Set
	if raw := cm.Data[LimitsKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &set); err != nil {
			return nil, sharedlimits.Set{}, fmt.Errorf("limits store: decoding %s in %s/%s: %w", LimitsKey, s.namespace, s.name, err)
		}
	}
	return &cm, set, nil
}

// retriable is a write lost to another writer: an update with a stale
// resourceVersion, or a create that another writer beat.
func retriable(err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
}
