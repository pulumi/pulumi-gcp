// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package gcp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// resources.go sets tfbridge.PythonInputTypeClassesAndDicts, which makes the generated Python
// SDK accept either style for input types:
//
//	gcp.compute.Firewall("fw", allows=[gcp.compute.FirewallAllowArgs(protocol="icmp")])  # class
//	gcp.compute.Firewall("fw", allows=[{"protocol": "icmp"}])                            # dict
//
// If the setting is lost, only the class form type-checks and dict-based programs start
// failing mypy/pyright. The generator itself is covered in pulumi/pulumi; this test only
// guards that the setting reaches the schema.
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
