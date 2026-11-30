package backend_test

import (
	"testing"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/backend/storetest"
)

func TestMemoryStoreConformance(t *testing.T) {
	storetest.Run(t, func(*testing.T) backend.JobStore { return backend.NewMemoryStore() })
}
