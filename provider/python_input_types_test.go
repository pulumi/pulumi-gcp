// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package gcp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The Python SDK is configured in resources.go with
// tfbridge.PythonInputTypeClassesAndDicts, so that users can pass either
// compute.FirewallAllowArgs(...) or a plain dict wherever an input type is expected. How the
// generator acts on the setting is covered in pulumi/pulumi; this guards that the setting
// reaches the schema.
func TestPythonInputTypesClassesAndDicts(t *testing.T) {
	var spec struct {
		Language struct {
			Python struct {
				InputTypes string `json:"inputTypes"`
			} `json:"python"`
		} `json:"language"`
	}
	require.NoError(t, json.Unmarshal(schemaBytes, &spec))
	require.Equal(t, "classes-and-dicts", spec.Language.Python.InputTypes)
}
