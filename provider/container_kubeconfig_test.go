// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package gcp

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	gcpProvider "github.com/hashicorp/terraform-provider-google-beta/google-beta/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestProviderExposesClusterKubeconfigs(t *testing.T) {
	p := Provider().P

	resource, ok := p.ResourcesMap().GetOk(containerClusterToken)
	require.True(t, ok, "resource %s missing", containerClusterToken)
	_, ok = resource.Schema().GetOk(kubeconfigsField)
	assert.True(t, ok, "resource %s has no %s attribute", containerClusterToken, kubeconfigsField)

	dataSource, ok := p.DataSourcesMap().GetOk(containerClusterToken)
	require.True(t, ok, "data source %s missing", containerClusterToken)
	_, ok = dataSource.Schema().GetOk(kubeconfigsField)
	assert.True(t, ok, "data source %s has no %s attribute", containerClusterToken, kubeconfigsField)
}

//nolint:staticcheck // SDKv2 deprecates Create/Read/Update, but they're the fields google_container_cluster sets.
func TestClusterKubeconfigsWrapEveryOperationThatReadsTheCluster(t *testing.T) {
	p := gcpProvider.Provider()
	addClusterKubeconfigs(p)

	res := p.ResourcesMap[containerClusterToken]
	ds := p.DataSourcesMap[containerClusterToken]
	require.NotNil(t, res, "resource %s missing", containerClusterToken)
	require.NotNil(t, ds, "data source %s missing", containerClusterToken)

	msg := "%s %s is no longer registered as a non-context function, so kubeconfigs is not set after it"
	assert.NotNil(t, res.Create, msg, containerClusterToken, "Create")
	assert.NotNil(t, res.Read, msg, containerClusterToken, "Read")
	assert.NotNil(t, res.Update, msg, containerClusterToken, "Update")
	assert.NotNil(t, ds.Read, msg, "data source "+containerClusterToken, "Read")
}

func TestClusterKubeconfigs(t *testing.T) {
	type want struct {
		server string
		hasCA  bool
	}

	const (
		name               = "gke_my-project_us-central1_my-cluster"
		ca                 = "Y2EtZGF0YQ=="
		dnsHost            = "gke-abc123.us-central1.gke.goog"
		publicIP           = "34.1.1.1"
		privateIP          = "10.0.0.2"
		region             = "us-central1"
		pcc                = "private_cluster_config"
		cpec               = "control_plane_endpoints_config"
		endpointKey        = "endpoint"
		privateEndpointKey = "private_endpoint"
	)

	tests := []struct {
		name     string
		location string
		state    map[string]interface{}
		wantName string
		want     map[string]want
	}{
		{
			name: "public cluster without private cluster config",
			state: map[string]interface{}{
				endpointKey: publicIP,
			},
			want: map[string]want{
				kubeconfigDefault:  {server: "https://" + publicIP, hasCA: true},
				kubeconfigPublicIP: {server: "https://" + publicIP, hasCA: true},
			},
		},
		{
			name: "private nodes with public and private endpoints",
			state: map[string]interface{}{
				endpointKey: publicIP,
				pcc: []interface{}{map[string]interface{}{
					"enable_private_nodes": true,
					"public_endpoint":      publicIP,
					privateEndpointKey:     privateIP,
				}},
			},
			want: map[string]want{
				kubeconfigDefault:   {server: "https://" + publicIP, hasCA: true},
				kubeconfigPublicIP:  {server: "https://" + publicIP, hasCA: true},
				kubeconfigPrivateIP: {server: "https://" + privateIP, hasCA: true},
			},
		},
		{
			name: "private endpoint only uses the private IP by default",
			state: map[string]interface{}{
				endpointKey: privateIP,
				pcc: []interface{}{map[string]interface{}{
					"enable_private_endpoint": true,
					privateEndpointKey:        privateIP,
				}},
			},
			want: map[string]want{
				kubeconfigDefault:   {server: "https://" + privateIP, hasCA: true},
				kubeconfigPrivateIP: {server: "https://" + privateIP, hasCA: true},
			},
		},
		{
			name: "DNS endpoint alongside IP endpoints",
			state: map[string]interface{}{
				endpointKey: publicIP,
				pcc: []interface{}{map[string]interface{}{
					"public_endpoint":  publicIP,
					privateEndpointKey: privateIP,
				}},
				cpec: []interface{}{map[string]interface{}{
					"dns_endpoint_config": []interface{}{map[string]interface{}{endpointKey: dnsHost}},
					"ip_endpoints_config": []interface{}{map[string]interface{}{"enabled": true}},
				}},
			},
			want: map[string]want{
				kubeconfigDefault:   {server: "https://" + publicIP, hasCA: true},
				kubeconfigPublicIP:  {server: "https://" + publicIP, hasCA: true},
				kubeconfigPrivateIP: {server: "https://" + privateIP, hasCA: true},
				kubeconfigDNS:       {server: "https://" + dnsHost, hasCA: false},
			},
		},
		{
			name: "IP endpoints disabled leaves only DNS",
			state: map[string]interface{}{
				endpointKey: "",
				pcc: []interface{}{map[string]interface{}{
					"enable_private_endpoint": true,
					privateEndpointKey:        privateIP,
				}},
				cpec: []interface{}{map[string]interface{}{
					"dns_endpoint_config": []interface{}{map[string]interface{}{endpointKey: dnsHost}},
					"ip_endpoints_config": []interface{}{map[string]interface{}{"enabled": false}},
				}},
			},
			want: map[string]want{
				kubeconfigDefault: {server: "https://" + dnsHost, hasCA: false},
				kubeconfigDNS:     {server: "https://" + dnsHost, hasCA: false},
			},
		},
		{
			name:     "zonal cluster is named after its zone",
			location: "us-central1-a",
			state: map[string]interface{}{
				endpointKey: publicIP,
			},
			wantName: "gke_my-project_us-central1-a_my-cluster",
			want: map[string]want{
				kubeconfigDefault:  {server: "https://" + publicIP, hasCA: true},
				kubeconfigPublicIP: {server: "https://" + publicIP, hasCA: true},
			},
		},
		{
			name:  "no endpoints yet",
			state: map[string]interface{}{},
			want:  nil,
		},
	}

	p := gcpProvider.Provider()
	addClusterKubeconfigs(p)
	clusterSchema := p.ResourcesMap[containerClusterToken].Schema

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			location := tt.location
			if location == "" {
				location = region
			}
			wantName := tt.wantName
			if wantName == "" {
				wantName = name
			}

			d := schema.TestResourceDataRaw(t, clusterSchema, map[string]interface{}{})
			d.SetId("projects/my-project/locations/" + location + "/clusters/my-cluster")
			state := map[string]interface{}{
				"name":        "my-cluster",
				"project":     "my-project",
				"location":    location,
				"master_auth": []interface{}{map[string]interface{}{"cluster_ca_certificate": ca}},
			}
			for k, v := range tt.state {
				state[k] = v
			}
			for k, v := range state {
				require.NoError(t, d.Set(k, v), "setting %s", k)
			}

			got, err := clusterKubeconfigs(d)
			require.NoError(t, err)

			if tt.want == nil {
				assert.Empty(t, got, "expected no kubeconfigs when the cluster has no endpoints")
				return
			}
			require.Len(t, got, 1)

			fields := []string{kubeconfigDefault, kubeconfigPublicIP, kubeconfigPrivateIP, kubeconfigDNS}
			for _, field := range fields {
				w, wanted := tt.want[field]
				raw, present := got[0][field]
				if !wanted {
					assert.False(t, present, "%s should not be set", field)
					continue
				}
				require.True(t, present, "%s should be set", field)

				var kc kubeconfig
				require.NoError(t, yaml.Unmarshal([]byte(raw.(string)), &kc), "%s is not valid YAML", field)
				require.Len(t, kc.Clusters, 1, field)
				require.Len(t, kc.Users, 1, field)
				require.Len(t, kc.Contexts, 1, field)

				assert.Equal(t, w.server, kc.Clusters[0].Cluster.Server, "%s server", field)
				if w.hasCA {
					assert.Equal(t, ca, kc.Clusters[0].Cluster.CertificateAuthorityData, "%s CA data", field)
				} else {
					assert.Empty(t, kc.Clusters[0].Cluster.CertificateAuthorityData, "%s should have no CA data", field)
				}
				assert.Equal(t, wantName, kc.CurrentContext, "%s current context", field)
				assert.Equal(t, wantName, kc.Clusters[0].Name, "%s cluster name", field)
				assert.Equal(t, wantName, kc.Contexts[0].Context.Cluster, "%s context cluster", field)
				assert.Equal(t, wantName, kc.Contexts[0].Context.User, "%s context user", field)
				assert.Equal(t, "gke-gcloud-auth-plugin", kc.Users[0].User.Exec.Command, "%s auth command", field)
				assert.True(t, kc.Users[0].User.Exec.ProvideClusterInfo, "%s provideClusterInfo", field)
			}
		})
	}
}

func TestRenderKubeconfig(t *testing.T) {
	tests := []struct {
		name   string
		server string
		caData string
		want   string
	}{
		{
			name:   "IP endpoint with CA data",
			server: "https://34.1.1.1",
			caData: "Y2EtZGF0YQ==",
			want: `apiVersion: v1
kind: Config
clusters:
- name: gke_my-project_us-central1_my-cluster
  cluster:
    server: https://34.1.1.1
    certificate-authority-data: Y2EtZGF0YQ==
contexts:
- name: gke_my-project_us-central1_my-cluster
  context:
    cluster: gke_my-project_us-central1_my-cluster
    user: gke_my-project_us-central1_my-cluster
current-context: gke_my-project_us-central1_my-cluster
users:
- name: gke_my-project_us-central1_my-cluster
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: gke-gcloud-auth-plugin
      installHint: Install gke-gcloud-auth-plugin for use with kubectl by following
        https://cloud.google.com/kubernetes-engine/docs/how-to/cluster-access-for-kubectl#install_plugin
      provideClusterInfo: true
`,
		},
		{
			name:   "DNS endpoint without CA data",
			server: "https://gke-abc123.us-central1.gke.goog",
			want: `apiVersion: v1
kind: Config
clusters:
- name: gke_my-project_us-central1_my-cluster
  cluster:
    server: https://gke-abc123.us-central1.gke.goog
contexts:
- name: gke_my-project_us-central1_my-cluster
  context:
    cluster: gke_my-project_us-central1_my-cluster
    user: gke_my-project_us-central1_my-cluster
current-context: gke_my-project_us-central1_my-cluster
users:
- name: gke_my-project_us-central1_my-cluster
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1beta1
      command: gke-gcloud-auth-plugin
      installHint: Install gke-gcloud-auth-plugin for use with kubectl by following
        https://cloud.google.com/kubernetes-engine/docs/how-to/cluster-access-for-kubectl#install_plugin
      provideClusterInfo: true
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := renderKubeconfig("gke_my-project_us-central1_my-cluster", tt.server, tt.caData)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

type kubeconfig struct {
	CurrentContext string `yaml:"current-context"`
	Clusters       []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Contexts []struct {
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
	Users []struct {
		User struct {
			Exec struct {
				Command            string `yaml:"command"`
				ProvideClusterInfo bool   `yaml:"provideClusterInfo"`
			} `yaml:"exec"`
		} `yaml:"user"`
	} `yaml:"users"`
}
