package server

import (
	"fmt"
	"io/fs"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/nativeauth/nativeauthtest"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

// TestMain lowers the PBKDF2 work factor for the whole package. Fixture
// accounts store nativeauthtest.PasswordHash; a default-cost hash would pay
// full production cost (about 1.5s under -race) on every sign-in.
func TestMain(m *testing.M) {
	hash, err := nativeauth.LowerPasswordCostForTests(nativeauthtest.Password)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	nativeauthtest.PasswordHash = hash
	// Tests read the started runs from the post response; give the decision
	// all the time a slow -race run needs. TestChannelPostDoesNotWaitForJudge
	// lowers it again.
	channelPostDecisionWait = 30 * time.Second
	// CI runs go test without building the UI; serve a stand-in so the SPA
	// routing tests check routing, not whether `make build-ui` ran.
	if _, err := fs.Stat(uiFS, "dist/index.html"); err != nil {
		uiFiles = func() (fs.FS, error) {
			return fstest.MapFS{
				"index.html":           {Data: []byte("<!doctype html><title>AT test UI</title>")},
				"manifest.webmanifest": {Data: []byte(`{"icons":[]}`)},
			}, nil
		}
	}
	code := m.Run()
	postgrestest.Release()
	os.Exit(code)
}
