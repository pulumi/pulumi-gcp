// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

//go:build python || all
// +build python all

package gcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pulumi/pulumi/pkg/v3/codegen/python"
	"github.com/pulumi/pulumi/pkg/v3/codegen/schema"
)

// Python SDK input types are generated as both classes and TypedDicts, so users can pass either
// compute.FirewallAllowArgs(...) or a plain dict. This is configured through
// tfbridge.PythonInfo.InputTypes in resources.go. The check lives at the codegen level because
// the behaviour is a property of the generated SDK source, not of the provider at runtime.
func TestPythonInputTypesClassesAndDicts(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(".", "cmd", "pulumi-resource-gcp", "schema.json"))
	require.NoError(t, err)

	var spec schema.PackageSpec
	require.NoError(t, json.Unmarshal(raw, &spec))

	pkg, diags, err := schema.BindSpec(spec, schema.NewPluginLoader(nil), schema.ValidationOptions{})
	require.NoError(t, err)
	require.False(t, diags.HasErrors(), diags.Error())

	files, err := python.GeneratePackage("test", pkg, nil, nil)
	require.NoError(t, err)

	inputs := string(files["pulumi_gcp/compute/_inputs.py"])
	require.NotEmpty(t, inputs)
	// Both forms of the same input type are generated.
	require.Contains(t, inputs, "class FirewallAllowArgsDict(TypedDict):")
	require.Contains(t, inputs, "class FirewallAllowArgs:")

	// Resource arguments accept either form.
	firewall := string(files["pulumi_gcp/compute/firewall.py"])
	require.Contains(t, firewall,
		"pulumi.Input[Union['FirewallAllowArgs', 'FirewallAllowArgsDict', 'outputs.FirewallAllow']]")
}
