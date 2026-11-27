package core_test

import (
	"errors"

	"github.com/VishiATChoudhary/ship/internal/store"
)

var errFake = errors.New("fake start failure")

func storeFilter(id string) store.EventFilter { return store.EventFilter{SandboxID: id, Limit: 500} }
