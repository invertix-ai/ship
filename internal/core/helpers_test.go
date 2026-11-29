package core_test

import (
	"errors"

	"github.com/invertix-ai/ship/internal/store"
)

var errFake = errors.New("fake start failure")

func storeFilter(id string) store.EventFilter { return store.EventFilter{SandboxID: id, Limit: 500} }
