// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package examples

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pulumi/providertest/pulumitest"
	"github.com/pulumi/providertest/pulumitest/assertpreview"
	"github.com/pulumi/providertest/pulumitest/assertrefresh"
	"github.com/pulumi/providertest/pulumitest/assertup"
	"github.com/pulumi/providertest/pulumitest/opttest"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/stretchr/testify/require"
)

// baseTestOptions is the pulumitest counterpart of getBaseOptions: it returns the options shared by every example,
// which run against the locally built provider in ../bin. Extra options (for example opttest.YarnLink) are appended.
func baseTestOptions(t *testing.T, extra ...opttest.Option) []opttest.Option {
	t.Helper()
	return append([]opttest.Option{
		opttest.LocalProviderPath("gcp", filepath.Join(getCwd(t), "..", "bin")),
	}, extra...)
}

// setBaseConfig applies the stack config that getBaseOptions passes to integration.ProgramTest.
func setBaseConfig(t *testing.T, pt *pulumitest.PulumiTest) {
	t.Helper()
	pt.SetConfig(t, "gcp:project", getProject())
	pt.SetConfig(t, "gcp:zone", getZone())
	pt.SetConfig(t, "gcp:region", getRegion())
}

// newExampleTest creates a pulumitest for the example in dir, with the base options and base stack config applied.
func newExampleTest(t *testing.T, dir string, extra ...opttest.Option) *pulumitest.PulumiTest {
	t.Helper()
	pt := pulumitest.NewPulumiTest(t, dir, baseTestOptions(t, extra...)...)
	setBaseConfig(t, pt)
	return pt
}

// lifecycleOptions tunes runLifecycle. The zero value matches the defaults of integration.ProgramTest.
type lifecycleOptions struct {
	// SkipRefresh skips the refresh step, like integration.ProgramTestOptions.SkipRefresh.
	SkipRefresh bool
	// ExpectRefreshChanges allows the refresh to report changes, like
	// integration.ProgramTestOptions.ExpectRefreshChanges.
	ExpectRefreshChanges bool
	// Validate, if set, runs after the empty preview and before the refresh, like
	// integration.ProgramTestOptions.ExtraRuntimeValidation. It receives the result of the initial up.
	Validate func(t *testing.T, up auto.UpResult)
}

// runLifecycle runs the sequence integration.ProgramTest performs for a single stage, as one call:
//
//  1. preview
//  2. up
//  3. preview and up again, both expected to have no changes
//  4. the optional Validate hook
//  5. refresh, expected to have no changes unless ExpectRefreshChanges is set
//
// It returns the result of the initial up.
func runLifecycle(t *testing.T, pt *pulumitest.PulumiTest, opts lifecycleOptions) auto.UpResult {
	t.Helper()

	pt.Preview(t)
	up := pt.Up(t)

	assertpreview.HasNoChanges(t, pt.Preview(t))
	assertup.HasNoChanges(t, pt.Up(t))

	if opts.Validate != nil {
		opts.Validate(t, up)
	}

	if !opts.SkipRefresh {
		refresh := pt.Refresh(t)
		if !opts.ExpectRefreshChanges {
			assertrefresh.HasNoChanges(t, refresh)
		}
	}
	return up
}

func TestCheckAPIEndpointRetries(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte("Hello World!"))
		}
	}))
	defer srv.Close()

	var got string
	checkAPIEndpoint(t, srv.URL, []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		func(body string) { got = body })
	require.Equal(t, "Hello World!", got)
	require.Equal(t, 3, calls)
}

func TestValidateAPIResult(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Hello World!"))
	}))
	defer srv.Close()

	up := auto.UpResult{Outputs: auto.OutputMap{"url": auto.OutputValue{Value: srv.URL}}}
	called := false
	validateAPIResult(t, up, func(body string) {
		called = true
		require.Equal(t, "Hello World!", body)
	})
	require.True(t, called)
}
