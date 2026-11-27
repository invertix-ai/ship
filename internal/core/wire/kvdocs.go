package wire

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/VishiATChoudhary/ship/internal/store"
)

// kvDocs stores JSON records of type T in one namespace of the store kv table. Lookups
// other than by key scan the namespace, which is fine at self-hosted scale.
type kvDocs[T any] struct {
	st *store.Store
	ns string
}

func (d kvDocs[T]) put(ctx context.Context, key string, v *T) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return d.st.KVPut(ctx, d.ns, key, b)
}

// get returns notFound when the key is missing.
func (d kvDocs[T]) get(ctx context.Context, key string, notFound error) (*T, error) {
	b, err := d.st.KVGet(ctx, d.ns, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, err
	}
	var v T
	return &v, json.Unmarshal(b, &v)
}

func (d kvDocs[T]) all(ctx context.Context) ([]*T, error) {
	m, err := d.st.KVList(ctx, d.ns, "")
	if err != nil {
		return nil, err
	}
	out := make([]*T, 0, len(m))
	for _, b := range m {
		var v T
		if json.Unmarshal(b, &v) == nil {
			out = append(out, &v)
		}
	}
	return out, nil
}

func (d kvDocs[T]) find(ctx context.Context, pred func(*T) bool, notFound error) (*T, error) {
	l, err := d.all(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range l {
		if pred(v) {
			return v, nil
		}
	}
	return nil, notFound
}

func (d kvDocs[T]) del(ctx context.Context, key string) error {
	return d.st.KVDelete(ctx, d.ns, key)
}
