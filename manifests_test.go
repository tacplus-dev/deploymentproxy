package deploymentproxy

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// TestTenantReaderRules proves deploymentproxy-tenant-reader grants exactly its reads, now with Deployments and
// StatefulSets (#65), and stays read-only: get, list and watch only, no secrets, configmaps, exec or wildcard, and
// not aggregated into admin, edit or view.
func TestTenantReaderRules(t *testing.T) {
	b, err := os.ReadFile("config/rbac/tenant_reader_cluster_role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(b, &role); err != nil {
		t.Fatal(err)
	}
	if role.Name != "deploymentproxy-tenant-reader" {
		t.Errorf("role name %q, want deploymentproxy-tenant-reader", role.Name)
	}
	for label := range role.Labels {
		if strings.HasPrefix(label, "rbac.authorization.k8s.io/aggregate-to-") {
			t.Errorf("unexpected aggregation label %q", label)
		}
	}
	if role.AggregationRule != nil {
		t.Errorf("unexpected aggregation rule %+v", role.AggregationRule)
	}

	verbs := []string{"get", "list", "watch"}
	want := []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods", "pods/log", "events"}, Verbs: verbs},
		{APIGroups: []string{"events.k8s.io"}, Resources: []string{"events"}, Verbs: verbs},
		{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets"}, Verbs: verbs},
	}
	if !reflect.DeepEqual(role.Rules, want) {
		t.Errorf("rules = %+v, want %+v", role.Rules, want)
	}
	for i, rule := range role.Rules {
		for _, verb := range rule.Verbs {
			switch verb {
			case "get", "list", "watch":
			default:
				t.Errorf("rule %d grants verb %q", i, verb)
			}
		}
		if slices.Contains(rule.APIGroups, "*") {
			t.Errorf("rule %d grants access to all API groups", i)
		}
		for _, resource := range rule.Resources {
			switch resource {
			case "*", "secrets", "configmaps", "pods/exec", "pods/attach", "pods/portforward":
				t.Errorf("rule %d grants access to resource %q", i, resource)
			}
		}
		if rule.ResourceNames != nil || rule.NonResourceURLs != nil {
			t.Errorf("rule %d sets resourceNames %v or nonResourceURLs %v", i, rule.ResourceNames, rule.NonResourceURLs)
		}
	}
}

// TestPodTemplatesSelectArm64 proves every pod deploymentproxy's manifests run schedules on arm64 nodes (#11):
// GKE taints Arm nodes kubernetes.io/arch=arm64:NoSchedule and adds the toleration only to a pod that selects
// arm64, so every pod template carries both the nodeSelector and the explicit toleration, which keeps it working
// on a cluster that does not add one.
func TestPodTemplatesSelectArm64(t *testing.T) {
	paths, err := filepath.Glob("config/*/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := corev1.Toleration{Key: "kubernetes.io/arch", Operator: corev1.TolerationOpEqual, Value: "arm64", Effect: corev1.TaintEffectNoSchedule}
	templates := 0
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, doc := range regexp.MustCompile(`(?m)^---\s*$`).Split(string(b), -1) {
			if strings.TrimSpace(doc) == "" {
				continue
			}
			var meta struct{ Kind string }
			if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
				t.Fatalf("%s, document %d: %v", path, i, err)
			}
			switch meta.Kind {
			case "Deployment", "DaemonSet", "StatefulSet":
			case "Pod", "Job", "CronJob", "ReplicaSet":
				t.Errorf("%s, document %d: a %s: add it to this test", path, i, meta.Kind)
				continue
			default:
				continue
			}
			// The three kinds have their pod template at spec.template.
			var w struct {
				Spec struct{ Template corev1.PodTemplateSpec }
			}
			if err := yaml.Unmarshal([]byte(doc), &w); err != nil {
				t.Fatalf("%s, document %d: %v", path, i, err)
			}
			spec := w.Spec.Template.Spec
			templates++
			if got := spec.NodeSelector["kubernetes.io/arch"]; got != "arm64" {
				t.Errorf("%s, %s: nodeSelector kubernetes.io/arch is %q, want arm64", path, meta.Kind, got)
			}
			found := false
			for _, tol := range spec.Tolerations {
				found = found || tol == want
			}
			if !found {
				t.Errorf("%s, %s: no toleration %+v", path, meta.Kind, want)
			}
		}
	}
	if templates == 0 {
		t.Fatal("no pod template found under config/")
	}
}

// Only fresh Kernel-owned children receive the provisioning role. StatefulSets
// create their own claims, so Kernel only needs to observe those claims.
func TestKernelTenantProvisioningRules(t *testing.T) {
	b, err := os.ReadFile("config/rbac/cluster_role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var candidate rbacv1.ClusterRole
		if err := yaml.UnmarshalStrict([]byte(doc), &candidate); err != nil {
			t.Fatal(err)
		}
		if candidate.Name == "deploymentproxy-kernel-provisioner" {
			role = candidate
		}
	}
	provision := []string{"get", "create"}
	want := []rbacv1.PolicyRule{
		{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets"}, Verbs: provision},
		{APIGroups: []string{""}, Resources: []string{"configmaps", "serviceaccounts", "services"}, Verbs: provision},
		{APIGroups: []string{"policy"}, Resources: []string{"poddisruptionbudgets"}, Verbs: provision},
		{APIGroups: []string{""}, Resources: []string{"persistentvolumeclaims"}, Verbs: []string{"get"}},
	}
	if !reflect.DeepEqual(role.Rules, want) || len(role.Labels) > 0 || role.AggregationRule != nil {
		t.Fatal("unexpected Kernel tenant provisioning role")
	}
}
