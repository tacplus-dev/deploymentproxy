package controller

import (
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"slices"

	"github.com/tacplus-dev/deploymentproxy/internal/config"
)

// The cluster pipeline defines this role and its admission policy.
const tenantJobRole = "deploymentproxy-tenant-jobs"

// desiredObjects are the objects deploymentproxy keeps in tenant namespace child of deployment, asked for by
// TenantNamespace owner in namespace parent. No NetworkPolicy: isolation is the bearer token checked at every door,
// not reachability (tacplus-dev/roadmap decisions/s2s-never-crosses-tenants-2026-10-31.md).
func desiredObjects(owner types.NamespacedName, child, deployment, parent string, cfg *config.Config) []client.Object {
	om := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{
			Namespace:   child,
			Name:        name,
			Labels:      map[string]string{OwnerLabel: deployment},
			Annotations: map[string]string{OwnerAnnotation: owner.String()},
		}
	}
	binding, role, account := RoleBindingName, AdminClusterRole, OperatorServiceAccount
	if slices.Contains(cfg.KernelDeployments, deployment) {
		binding, role, account = kernelRole, kernelRole, "kernel"
	}
	objs := []client.Object{
		// Bind only the deployment account selected for this namespace.
		&rbacv1.RoleBinding{
			ObjectMeta: om(binding),
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account, Namespace: parent}},
		},
		// No load balancers or node ports, whatever the deployment's limits.
		&corev1.ResourceQuota{
			ObjectMeta: om(QuotaName),
			Spec:       corev1.ResourceQuotaSpec{Hard: cfg.QuotaFor(deployment)},
		},
	}
	if account := cfg.TenantJobAccounts[deployment]; account != "" && slices.Contains(cfg.KernelDeployments, deployment) {
		objs = append(objs, &rbacv1.RoleBinding{
			ObjectMeta: om(tenantJobRole),
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: tenantJobRole},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account, Namespace: parent}},
		})
	}
	if readers := cfg.ReadersFor(deployment); len(readers) > 0 {
		// The deployment's deploy account reads its pods, their logs and events, Deployments and
		// StatefulSets, for its post-deploy checks.
		objs = append(objs, &rbacv1.RoleBinding{
			ObjectMeta: om(ReaderRoleBindingName),
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: ReaderClusterRole},
			Subjects:   readers,
		})
	}
	return objs
}

// unwantedObjects are the objects deploymentproxy keeps in tenant namespace child of deployment only when
// configured, and deletes when not: the reader binding, when the deployment has no readers.
func unwantedObjects(child, deployment string, cfg *config.Config) []client.Object {
	if len(cfg.ReadersFor(deployment)) > 0 {
		return nil
	}
	return []client.Object{&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: ReaderRoleBindingName}}}
}
