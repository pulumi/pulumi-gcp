//nolint:goconst // repeated literals are test fixture data
package gcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/option"

	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	"github.com/pulumi/pulumi-terraform-bridge/v3/unstable/testutil"
	"github.com/pulumi/pulumi/sdk/v3/go/common/diag"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
)

func RegionListReturnHandler(regions []string) func(http.ResponseWriter, *http.Request) {
	regionList := make([]*compute.Region, 0, len(regions))
	for _, region := range regions {
		regionList = append(regionList, &compute.Region{Name: region})
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		resp := &compute.RegionList{
			Items: regionList,
		}
		b, err := json.Marshal(resp)
		if err != nil {
			http.Error(w, "unable to marshal request: "+err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(b)
	}
}

func TestPreConfigureCallbackNoErrWhenRegionMatches(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}
	var credentialsValidationRun atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(RegionListReturnHandler([]string{"region1"})))
	defer ts.Close()

	t.Setenv("GOOGLE_PROJECT", "myproject")
	t.Setenv("GOOGLE_REGION", "region1")

	preConfigureCall := preConfigureCallbackWithLogger(
		&credentialsValidationRun, []option.ClientOption{
			option.WithoutAuthentication(), option.WithEndpoint(ts.URL),
		},
	)
	err := preConfigureCall(context.Background(), nil, nil, nil)
	require.NoError(t, err)
}

func TestPreConfigureCallbackNoErrWhenRegionDifferent(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}
	var credentialsValidationRun atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(RegionListReturnHandler([]string{"region1"})))
	defer ts.Close()

	t.Setenv("GOOGLE_PROJECT", "myproject")
	t.Setenv("GOOGLE_REGION", "region2")

	preConfigureCall := preConfigureCallbackWithLogger(
		&credentialsValidationRun, []option.ClientOption{
			option.WithoutAuthentication(), option.WithEndpoint(ts.URL),
		},
	)

	ctx := testutil.InitLogging(t, context.Background(), nil)

	err := preConfigureCall(ctx, nil, nil, nil)
	require.NoError(t, err)
}

func TestPreConfigureCallbackNoErrWhenRegionCheckSkipped(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}
	var credentialsValidationRun atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(RegionListReturnHandler([]string{"region1"})))
	defer ts.Close()

	t.Setenv("GOOGLE_PROJECT", "myproject")
	t.Setenv("GOOGLE_REGION", "region2")
	t.Setenv("PULUMI_GCP_SKIP_REGION_VALIDATION", "true")

	preConfigureCall := preConfigureCallbackWithLogger(
		&credentialsValidationRun, []option.ClientOption{
			option.WithoutAuthentication(), option.WithEndpoint(ts.URL),
		},
	)

	err := preConfigureCall(context.Background(), nil, nil, nil)
	require.NoError(t, err)
}

// TestPreConfigureCallbackSkipRegionValidationConfig checks that skipRegionValidation is
// respected when Pulumi string-encodes the bool value.
func TestPreConfigureCallbackSkipRegionValidationConfig(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(RegionListReturnHandler([]string{"region1"})))
	t.Cleanup(ts.Close)

	regionWarning := []string{fmt.Sprintf(wrongRegionErr, "region2", "myproject")}

	tests := []struct {
		name     string
		value    resource.PropertyValue
		expected []string
	}{
		{"bool true", resource.NewProperty(true), nil},
		{"string true", resource.NewProperty("true"), nil},
		{"bool false", resource.NewProperty(false), regionWarning},
		{"string false", resource.NewProperty("false"), regionWarning},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			expectedLogs := &expectLogs{t, tt.expected}
			defer expectedLogs.assertDone()

			ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
			callback := preConfigureCallbackWithLogger(new(atomic.Bool), []option.ClientOption{
				option.WithoutAuthentication(), option.WithEndpoint(ts.URL),
			})

			require.NoError(t, callback(ctx, nil, resource.PropertyMap{
				"accessToken":          resource.NewProperty("fake-token"),
				"project":              resource.NewProperty("myproject"),
				"region":               resource.NewProperty("region2"),
				"skipRegionValidation": tt.value,
			}, nil))
		})
	}
}

func RegionListErrorHandler(message string, status int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, message, status)
	}
}

func TestPreConfigureCallbackNoErrWhenRegionListCallErrors(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}
	var credentialsValidationRun atomic.Bool

	ts := httptest.NewServer(http.HandlerFunc(
		RegionListErrorHandler("Error with region list", http.StatusBadRequest)),
	)
	defer ts.Close()

	t.Setenv("GOOGLE_PROJECT", "myproject")
	t.Setenv("GOOGLE_REGION", "region2")

	preConfigureCall := preConfigureCallbackWithLogger(
		&credentialsValidationRun, []option.ClientOption{
			option.WithoutAuthentication(), option.WithEndpoint(ts.URL),
		},
	)
	ctx := testutil.InitLogging(t, context.Background(), nil)
	err := preConfigureCall(ctx, nil, nil, nil)
	require.NoError(t, err)
}

func TestPreConfigureCallbackForwardsTokenSourceToRegionList(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}

	t.Setenv("GOOGLE_PROJECT", "myproject")
	t.Setenv("GOOGLE_REGION", "us-central1")
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "ya29.fake-token-for-regression-test")

	// Point every well-known ADC location at an empty dir so the regions client
	// can only authenticate via the access token above. Without this, a
	// developer with cached `gcloud auth application-default login` credentials
	// would mask the regression.
	emptyDir := t.TempDir()
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("HOME", emptyDir)
	t.Setenv("CLOUDSDK_CONFIG", emptyDir)
	t.Setenv("APPDATA", emptyDir)
	t.Setenv("USERPROFILE", emptyDir)

	logs := &rejectWarning{t: t, banned: "could not find default credentials"}
	ctx := testutil.InitLogging(t, context.Background(), logs)

	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)
	require.NoError(t, callback(ctx, nil, nil, nil))
}

// rejectWarning fails the test if any warning contains the banned substring.
type rejectWarning struct {
	t      *testing.T
	banned string
}

func (r *rejectWarning) Log(_ context.Context, sev diag.Severity, urn resource.URN, msg string) error {
	if sev == diag.Warning {
		assert.NotContainsf(r.t, msg, r.banned, "unexpected warning for URN %s", urn)
	}
	return nil
}

func (r *rejectWarning) LogStatus(_ context.Context, sev diag.Severity, urn resource.URN, msg string) error {
	assert.Failf(r.t, "Unexpected status", "log: %s@%s: %q", sev, urn, msg)
	return nil
}

func TestPreConfigureCallbackNoWarningWhenNoProjectEnvSet(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}

	expectedLogs := &expectLogs{t, nil}
	defer expectedLogs.assertDone()

	ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)

	t.Setenv("PULUMI_GCP_DISABLE_GLOBAL_PROJECT_WARNING", "true")

	assert.NoError(t, callback(ctx, nil, nil, nil))
}

func TestPreConfigureCallbackNoWarningWhenNoProjectConfigSet(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}

	expectedLogs := &expectLogs{t, nil}
	defer expectedLogs.assertDone()

	ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)

	assert.NoError(t, callback(ctx, nil, resource.PropertyMap{
		"disableGlobalProjectWarning": resource.NewProperty(true),
	}, nil))
}

// TestPreConfigureCallbackNoWarningWhenNoProjectConfigSetMistyped checks that we still
// skip the warning when Pulumi string-encodes the bool value.
//
// Repro for https://github.com/pulumi/pulumi-gcp/issues/2928
func TestPreConfigureCallbackNoWarningWhenNoProjectConfigSetMistyped(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}

	expectedLogs := &expectLogs{t, nil}
	defer expectedLogs.assertDone()

	ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)

	assert.NoError(t, callback(ctx, nil, resource.PropertyMap{
		"disableGlobalProjectWarning": resource.NewProperty("true"),
	}, nil))
}

func TestPreConfigureCallbackNoWarningWhenProjectSet(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}

	expectedLogs := &expectLogs{t, nil}
	defer expectedLogs.assertDone()

	ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)

	assert.NoError(t, callback(ctx, nil, resource.PropertyMap{
		"project":              resource.NewProperty("my-project"),
		"skipRegionValidation": resource.NewProperty(true),
	}, nil))
}

func TestPreConfigureCallbackWarningWhenNoProject(t *testing.T) {
	if testing.Short() {
		t.Skipf("Skipping in testing.Short() mode, assuming this is a CI run without GCP creds")
	}
	expectedLogs := &expectLogs{t, []string{noProjectErr}}
	defer expectedLogs.assertDone()

	t.Setenv("GOOGLE_PROJECT", "")

	ctx := testutil.InitLogging(t, context.Background(), expectedLogs)
	callback := preConfigureCallbackWithLogger(new(atomic.Bool), nil)

	assert.NoError(t, callback(ctx, nil, nil, nil))
}

type expectLogs struct {
	t *testing.T

	expected []string
}

func (e *expectLogs) Log(_ context.Context, sev diag.Severity, urn resource.URN, msg string) error {
	assert.Equal(e.t, diag.Warning, sev, "Expect all logs to be warnings")
	assert.Empty(e.t, urn, "Expected an empty URN for provider logs")

	if len(e.expected) == 0 {
		assert.Fail(e.t, "No logs were expected")
	} else if e.expected[0] == msg {
		e.expected = e.expected[1:] // Pop the message from the expected stack
	} else {
		assert.Failf(e.t, "unexpected log", "%q", msg)
	}
	return nil
}
func (e *expectLogs) LogStatus(_ context.Context, sev diag.Severity, urn resource.URN, msg string) error {
	assert.Failf(e.t, "Unexpected status", "log: %s@%s: %q", sev, urn, msg)
	return nil
}

func (e *expectLogs) assertDone() {
	if len(e.expected) == 0 {
		return
	}
	assert.Fail(e.t, "un-popped logs found", "logs: %#v", e.expected)
}

func TestPreConfigureCallbackCredentialsHint(t *testing.T) {
	tests := []struct {
		name        string
		credentials string
		wantHint    bool
	}{
		{"no credentials", "", true},
		{"malformed credentials", `{"type": `, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Hide any credentials on this machine, so that only the ones under test are found.
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLOUDSDK_CONFIG", home)
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
			t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "")
			t.Setenv("GOOGLE_CLOUD_KEYFILE_JSON", "")
			t.Setenv("GCLOUD_KEYFILE_JSON", "")
			t.Setenv("GOOGLE_CREDENTIALS", tt.credentials)
			t.Setenv("GOOGLE_PROJECT", "myproject")

			var credentialsValidationRun atomic.Bool
			ctx := testutil.InitLogging(t, context.Background(), nil)
			err := preConfigureCallbackWithLogger(&credentialsValidationRun, nil)(ctx, nil, nil, nil)

			var failure tfbridge.CheckFailureError
			require.ErrorAs(t, err, &failure)
			require.Len(t, failure.Failures, 1)
			assert.Contains(t, failure.Failures[0].Reason, "failed to load application credentials.")
			assert.NotContains(t, failure.Failures[0].Reason, "pulumi env setup")
			hint := failure.Failures[0].Hint
			if !tt.wantHint {
				assert.Nil(t, hint)
			} else {
				require.NotNil(t, hint)
				assert.Equal(t, tfbridge.HintDynamicCredentials, hint.Kind)
				assert.Contains(t, hint.Message, "`pulumi env setup gcp`")
			}
		})
	}
}
