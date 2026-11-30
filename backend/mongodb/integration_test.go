package mongodb

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/backend/storetest"
)

// Integration tests run against a real server when GOKUE_MONGODB_URI is set,
// for example:
//
//	docker run -d -p 27017:27017 mongo:7
//	GOKUE_MONGODB_URI=mongodb://localhost:27017 go test -race ./...
//
// Each test uses its own collection, dropped on cleanup.
func newIntegrationStore(t *testing.T) *MongoJobStore {
	t.Helper()
	uri := os.Getenv("GOKUE_MONGODB_URI")
	if uri == "" {
		t.Skip("GOKUE_MONGODB_URI not set; skipping MongoDB integration test")
	}
	collection := fmt.Sprintf("jobs_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	open := func(ctx context.Context) *MongoJobStore {
		conn, err := NewMongoDBConnection(uri)
		if err != nil {
			t.Fatal(err)
		}
		store, err := NewMongoJobStore(conn, "gokue_test", collection)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		return store
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := open(ctx)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = store.Close(ctx)
		// The test may have closed store, so drop through a new connection.
		cleanup := open(ctx)
		if coll, err := cleanup.collectionHandle(); err == nil {
			_ = coll.Drop(ctx)
		}
		_ = cleanup.Close(ctx)
	})
	return store
}

func TestIntegrationConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) backend.JobStore { return newIntegrationStore(t) })
}
