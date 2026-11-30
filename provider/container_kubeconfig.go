// Copyright 2016-2026, Pulumi Corporation.  All rights reserved.

package gcp

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/pulumi/pulumi-terraform-bridge/v3/pkg/tfbridge"
	"gopkg.in/yaml.v3"
)

const (
	kubeconfigsField = "kubeconfigs"

	kubeconfigDefault   = "default"
	kubeconfigPublicIP  = "public_ip"
	kubeconfigPrivateIP = "private_ip"
	kubeconfigDNS       = "dns"

	gkeAuthPluginInstallHint = "Install gke-gcloud-auth-plugin for use with kubectl by following " +
		"https://cloud.google.com/kubernetes-engine/docs/how-to/cluster-access-for-kubectl#install_plugin"
)

// addClusterKubeconfigs adds a computed kubeconfigs block to google_container_cluster (resource and data source).
// Upstream has no such attribute, and generating it here keeps it available in every SDK without overlays.
//
//nolint:staticcheck // Upstream registers the deprecated non-context CRUD functions, so those are what we wrap.
func addClusterKubeconfigs(p *schema.Provider) {
	res, ok := p.ResourcesMap[containerClusterToken]
	if !ok {
		panic(fmt.Sprintf("resource %q not found in upstream provider", containerClusterToken))
	}
	ds, ok := p.DataSourcesMap[containerClusterToken]
	if !ok {
		panic(fmt.Sprintf("data source %q not found in upstream provider", containerClusterToken))
	}
	for _, field := range []string{"endpoint", "master_auth", "private_cluster_config", "control_plane_endpoints_config"} {
		if _, ok := res.Schema[field]; !ok {
			panic(fmt.Sprintf("%s.%s not found in upstream provider", containerClusterToken, field))
		}
	}

	if res.Create == nil || res.Read == nil || res.Update == nil || ds.Read == nil {
		panic(fmt.Sprintf("%s no longer uses the CRUD functions that kubeconfigs wraps", containerClusterToken))
	}

	res.Schema[kubeconfigsField] = kubeconfigsSchema(
		" Existing clusters get this value on the next refresh or update.")
	ds.Schema[kubeconfigsField] = kubeconfigsSchema("")

	// Create and Update call upstream's read function directly rather than through the schema,
	// so wrapping Read alone would leave kubeconfigs unset after those operations.
	res.Create = withKubeconfigs(res.Create)
	res.Read = withKubeconfigs(res.Read)
	res.Update = withKubeconfigs(res.Update)
	ds.Read = withKubeconfigs(ds.Read)
}

// kubeconfigsFieldInfo exposes kubeconfigs as a single object. SDKv2 rejects MaxItems on computed-only
// fields, so the flattening has to be declared on the Pulumi side.
func kubeconfigsFieldInfo() map[string]*tfbridge.SchemaInfo {
	return map[string]*tfbridge.SchemaInfo{
		kubeconfigsField: {MaxItemsOne: tfbridge.True()},
	}
}

func kubeconfigsSchema(extraDescription string) *schema.Schema {
	str := func(description string) *schema.Schema {
		return &schema.Schema{Type: schema.TypeString, Computed: true, Description: description}
	}
	return &schema.Schema{
		Type:     schema.TypeList,
		Computed: true,
		Description: "Kubeconfigs for connecting to the cluster, one for each control plane endpoint. " +
			"Each authenticates with `gke-gcloud-auth-plugin`, which must be installed wherever the kubeconfig is used." +
			extraDescription,
		Elem: &schema.Resource{
			Schema: map[string]*schema.Schema{
				kubeconfigDefault: str("Kubeconfig for the endpoint that `gcloud container clusters get-credentials` " +
					"uses by default: the cluster's `endpoint`, or its DNS endpoint when IP endpoints are disabled."),
				kubeconfigPublicIP: str("Kubeconfig for the cluster's public IP endpoint. " +
					"Empty when the cluster has no public endpoint or IP endpoints are disabled."),
				kubeconfigPrivateIP: str("Kubeconfig for the cluster's private IP endpoint, equivalent to " +
					"`gcloud container clusters get-credentials --internal-ip`. " +
					"Empty when the cluster has no private endpoint."),
				kubeconfigDNS: str("Kubeconfig for the cluster's DNS endpoint, equivalent to " +
					"`gcloud container clusters get-credentials --dns-endpoint`. " +
					"Empty when the DNS endpoint is not enabled."),
			},
		},
	}
}

type crudFunc = func(*schema.ResourceData, interface{}) error

func withKubeconfigs(f crudFunc) crudFunc {
	return func(d *schema.ResourceData, meta interface{}) error {
		if err := f(d, meta); err != nil {
			return err
		}
		if d.Id() == "" {
			return nil
		}
		kubeconfigs, err := clusterKubeconfigs(d)
		if err != nil {
			return err
		}
		return d.Set(kubeconfigsField, kubeconfigs)
	}
}

// clusterKubeconfigs picks endpoints the same way `gcloud container clusters get-credentials` does.
func clusterKubeconfigs(d *schema.ResourceData) ([]map[string]interface{}, error) {
	getString := func(key string) string {
		s, _ := d.Get(key).(string)
		return s
	}

	name := fmt.Sprintf("gke_%s_%s_%s", getString("project"), getString("location"), getString("name"))
	ca := getString("master_auth.0.cluster_ca_certificate")
	endpoint := getString("endpoint")

	// The block is absent on clusters that predate it, and absence means IP endpoints are enabled.
	ipEndpoints, _ := d.Get("control_plane_endpoints_config.0.ip_endpoints_config").([]interface{})
	ipEnabled := len(ipEndpoints) == 0 || d.Get("control_plane_endpoints_config.0.ip_endpoints_config.0.enabled").(bool)

	publicIP := getString("private_cluster_config.0.public_endpoint")
	if publicIP == "" && !d.Get("private_cluster_config.0.enable_private_endpoint").(bool) {
		publicIP = endpoint
	}
	privateIP := getString("private_cluster_config.0.private_endpoint")
	dns := getString("control_plane_endpoints_config.0.dns_endpoint_config.0.endpoint")
	if !ipEnabled {
		publicIP, privateIP = "", ""
	}

	result := map[string]interface{}{}
	add := func(field, host, caData string) error {
		if host == "" {
			return nil
		}
		kubeconfig, err := renderKubeconfig(name, "https://"+host, caData)
		if err != nil {
			return err
		}
		result[field] = kubeconfig
		return nil
	}

	defaultHost, defaultCA := endpoint, ca
	if endpoint == "" {
		// The DNS endpoint serves a publicly trusted certificate, so it needs no CA data.
		defaultHost, defaultCA = dns, ""
	}
	for _, kc := range []struct{ field, host, ca string }{
		{kubeconfigDefault, defaultHost, defaultCA},
		{kubeconfigPublicIP, publicIP, ca},
		{kubeconfigPrivateIP, privateIP, ca},
		{kubeconfigDNS, dns, ""},
	} {
		if err := add(kc.field, kc.host, kc.ca); err != nil {
			return nil, err
		}
	}
	if len(result) == 0 {
		return nil, nil
	}
	return []map[string]interface{}{result}, nil
}

type kubeconfig struct {
	APIVersion     string              `yaml:"apiVersion"`
	Kind           string              `yaml:"kind"`
	Clusters       []kubeconfigCluster `yaml:"clusters"`
	Contexts       []kubeconfigContext `yaml:"contexts"`
	CurrentContext string              `yaml:"current-context"`
	Users          []kubeconfigUser    `yaml:"users"`
}

type kubeconfigCluster struct {
	Name    string `yaml:"name"`
	Cluster struct {
		Server                   string `yaml:"server"`
		CertificateAuthorityData string `yaml:"certificate-authority-data,omitempty"`
	} `yaml:"cluster"`
}

type kubeconfigContext struct {
	Name    string `yaml:"name"`
	Context struct {
		Cluster string `yaml:"cluster"`
		User    string `yaml:"user"`
	} `yaml:"context"`
}

type kubeconfigUser struct {
	Name string `yaml:"name"`
	User struct {
		Exec struct {
			APIVersion         string `yaml:"apiVersion"`
			Command            string `yaml:"command"`
			InstallHint        string `yaml:"installHint"`
			ProvideClusterInfo bool   `yaml:"provideClusterInfo"`
		} `yaml:"exec"`
	} `yaml:"user"`
}

func renderKubeconfig(name, server, caData string) (string, error) {
	cluster := kubeconfigCluster{Name: name}
	cluster.Cluster.Server = server
	cluster.Cluster.CertificateAuthorityData = caData

	context := kubeconfigContext{Name: name}
	context.Context.Cluster = name
	context.Context.User = name

	user := kubeconfigUser{Name: name}
	user.User.Exec.APIVersion = "client.authentication.k8s.io/v1beta1"
	user.User.Exec.Command = "gke-gcloud-auth-plugin"
	user.User.Exec.InstallHint = gkeAuthPluginInstallHint
	user.User.Exec.ProvideClusterInfo = true

	out, err := yaml.Marshal(kubeconfig{
		APIVersion:     "v1",
		Kind:           "Config",
		Clusters:       []kubeconfigCluster{cluster},
		Contexts:       []kubeconfigContext{context},
		CurrentContext: name,
		Users:          []kubeconfigUser{user},
	})
	if err != nil {
		return "", fmt.Errorf("rendering kubeconfig for %s: %w", name, err)
	}
	return string(out), nil
}
