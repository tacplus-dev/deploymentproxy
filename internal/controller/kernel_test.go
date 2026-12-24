package controller

import (
	"context"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestKernelProvisioning(t *testing.T) {
	ctx := context.Background()
	setConfig(t, testConfig+"\nkernelDeployments: [freshone, freshtwo]\n")
	account := func(ns, name string) client.Client {
		c, err := client.New(impersonate(adminCfg, ns, name), client.Options{Scheme: scheme})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	forbidden := func(operation string, err error) {
		t.Helper()
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: got %v, want Forbidden", operation, err)
		}
	}
	const tid = "00000001"
	for _, fleet := range []string{"freshone", "freshtwo"} {
		ns := "tac-" + fleet
		deploymentNamespace(t, ns, fleet)
		if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
			t.Fatal(err)
		}
		kernel := account(ns, "kernel")
		tn := newTenantNamespace(ns, tid, tid)
		if err := kernel.Create(ctx, tn); err != nil {
			t.Fatal(err)
		}
		got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
		if got.Status.Namespace != ns+"-"+tid {
			t.Fatalf("child %q", got.Status.Namespace)
		}
		forbidden("write status", kernel.Status().Update(ctx, got))
		forbidden("delete request", kernel.Delete(ctx, got))
		forbidden("change request", kernel.Update(ctx, got))
		forbidden("operator request", account(ns, "operator").Create(ctx, newTenantNamespace(ns, "abcdefgh", "abcdefgh")))
		key := client.ObjectKey{Namespace: got.Status.Namespace, Name: "stratum"}
		for _, obj := range []client.Object{&appsv1.StatefulSet{}, &corev1.PersistentVolumeClaim{}} {
			eventually(t, func() error {
				err := kernel.Get(ctx, key, obj)
				if !apierrors.IsNotFound(err) {
					return fmt.Errorf("read own %T: %v", obj, err)
				}
				return nil
			})
			forbidden("operator child", account(ns, "operator").Get(ctx, key, obj))
		}
		forbidden("secret", kernel.Get(ctx, key, &corev1.Secret{}))
		forbidden("role binding", kernel.Get(ctx, key, &rbacv1.RoleBinding{}))
		if err := kernel.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: key.Namespace}}); err != nil {
			t.Fatal(err)
		}
		forbidden("create claim", kernel.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: key.Namespace}}))
	}
	for _, pair := range [][2]string{{"tac-freshone", "tac-freshtwo"}, {"tac-freshtwo", "tac-freshone"}} {
		k := account(pair[0], "kernel")
		forbidden("other fleet config", k.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: pair[1] + "-" + tid}}))
		forbidden("other fleet request", k.Create(ctx, newTenantNamespace(pair[1], "abcdefgh", "abcdefgh")))
		forbidden("other fleet claim", k.Get(ctx, client.ObjectKey{Namespace: pair[1] + "-" + tid, Name: "stratum"}, &corev1.PersistentVolumeClaim{}))
	}
}

func TestKernelOwnerMismatch(t *testing.T) {
	// With the Kernel request binding in place, missing opt-in must never
	// yield a tenant binding to the legacy Operator.
	ctx := context.Background()
	const ns = "tac-freshmissing"
	deploymentNamespace(t, ns, "freshmissing")
	create(t, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "deploymentproxy-tenantnamespaces", Namespace: ns}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "deploymentproxy-tenantnamespaces"}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "kernel", Namespace: ns}}})
	tn := newTenantNamespace(ns, "abcd1234", "abcd1234")
	create(t, tn)
	eventually(t, func() error {
		got := tn.DeepCopy()
		if err := admin.Get(ctx, client.ObjectKeyFromObject(tn), got); err != nil {
			return err
		}
		for _, c := range got.Status.Conditions {
			if c.Type == "Ready" {
				if c.Status != metav1.ConditionFalse || c.Reason != "ProvisionerMismatch" {
					t.Fatalf("inconsistent owner, got %s/%s", c.Status, c.Reason)
				}
				return nil
			}
		}
		return fmt.Errorf("no condition")
	})
}

func TestKernelRequiresFreshChild(t *testing.T) {
	const ns = "tac-oldchild"
	deploymentNamespace(t, ns, "oldchild")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	if err := applyFile(context.Background(), admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	setConfig(t, testConfig+"\nkernelDeployments: [oldchild]\n")
	waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
}
func TestKernelRejectsMixedSubjects(t *testing.T) {
	const ns = "tac-mixedowner"
	deploymentNamespace(t, ns, "mixedowner")
	setConfig(t, testConfig+"\nkernelDeployments: [mixedowner]\n")
	ctx := context.Background()
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	rb := &rbacv1.RoleBinding{}
	key := client.ObjectKey{Namespace: ns, Name: "deploymentproxy-tenantnamespaces"}
	if err := admin.Get(ctx, key, rb); err != nil {
		t.Fatal(err)
	}
	rb.Subjects = append(rb.Subjects, rbacv1.Subject{Kind: "ServiceAccount", Name: "operator", Namespace: ns})
	if err := admin.Update(ctx, rb); err != nil {
		t.Fatal(err)
	}
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	if _, err := getNamespace(ns + "-abc12345"); !apierrors.IsNotFound(err) {
		t.Fatalf("mixed subjects created a child: %v", err)
	}
}

func TestKernelRequiresRequestBinding(t *testing.T) {
	const ns = "tac-unbound"
	deploymentNamespace(t, ns, "unbound")
	setConfig(t, testConfig+"\nkernelDeployments: [unbound]\n")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	if _, err := getNamespace(ns + "-abc12345"); !apierrors.IsNotFound(err) {
		t.Fatalf("child without requester binding: %v", err)
	}
}

func TestKernelChildNeverBecomesOperatorManaged(t *testing.T) {
	ctx := context.Background()
	const ns = "tac-norevert"
	deploymentNamespace(t, ns, "norevert")
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	setConfig(t, testConfig+"\nkernelDeployments: [norevert]\n")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	child := waitReady(t, tn, metav1.ConditionTrue, ReasonReady).Status.Namespace
	if err := admin.Delete(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "deploymentproxy-tenantnamespaces"}}); err != nil {
		t.Fatal(err)
	}
	setConfig(t, testConfig)
	waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	if err := admin.Get(ctx, client.ObjectKey{Namespace: child, Name: RoleBindingName}, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
		t.Fatalf("unexpected Operator binding: %v", err)
	}
}

func TestKernelJobBinding(t *testing.T) {
	ctx := context.Background()
	const parent = "tac-jobfleet"
	const fleet = "jobfleet"
	const tid = "abcd1234"
	const role = "deploymentproxy-tenant-jobs"
	const base = testConfig + "\nkernelDeployments: [jobfleet]\n"
	setConfig(t, base+"tenantJobAccounts: {jobfleet: worker}\n")
	deploymentNamespace(t, parent, fleet)
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": parent}); err != nil {
		t.Fatal(err)
	}
	create(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role}, Rules: []rbacv1.PolicyRule{{APIGroups: []string{"batch"}, Resources: []string{"jobs"}, Verbs: []string{"create"}}}})
	tn := newTenantNamespace(parent, tid, tid)
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	key := client.ObjectKey{Namespace: got.Status.Namespace, Name: role}
	var rb rbacv1.RoleBinding
	if err := admin.Get(ctx, key, &rb); err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef != (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}) || len(rb.Subjects) != 1 || rb.Subjects[0] != (rbacv1.Subject{Kind: "ServiceAccount", Name: "worker", Namespace: parent}) {
		t.Fatal("wrong job binding")
	}
	setConfig(t, base)
	eventually(t, func() error {
		if err := admin.Get(ctx, key, &rb); !apierrors.IsNotFound(err) {
			return fmt.Errorf("binding still present: %v", err)
		}
		return nil
	})
	setConfig(t, base+"tenantJobAccounts: {jobfleet: worker}\n")
	eventually(t, func() error { return admin.Get(ctx, key, &rb) })
	// Remove just the owner selection, leaving a now-inactive mapping.
	setConfig(t, testConfig+"\ntenantJobAccounts: {jobfleet: worker}\n")
	waitReady(t, tn, metav1.ConditionFalse, ReasonProvisionerMismatch)
	if err := admin.Get(ctx, key, &rb); !apierrors.IsNotFound(err) {
		t.Fatal("binding survived partial withdrawal")
	}
	setConfig(t, base+"tenantJobAccounts: {jobfleet: worker}\n")
	eventually(t, func() error { return admin.Get(ctx, key, &rb) })
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	// Withdrawal must work even when the parent request binding is gone.
	var parentBinding rbacv1.RoleBinding
	if err := admin.Get(ctx, client.ObjectKey{Namespace: parent, Name: "deploymentproxy-tenantnamespaces"}, &parentBinding); err != nil {
		t.Fatal(err)
	}
	if err := admin.Delete(ctx, &parentBinding); err != nil {
		t.Fatal(err)
	}
	setConfig(t, base)
	eventually(t, func() error {
		if err := admin.Get(ctx, key, &rb); !apierrors.IsNotFound(err) {
			return fmt.Errorf("binding survived missing provisioner: %v", err)
		}
		return nil
	})
	parentBinding.ObjectMeta = metav1.ObjectMeta{Namespace: parent, Name: parentBinding.Name}
	create(t, &parentBinding)
	setConfig(t, base+"tenantJobAccounts: {jobfleet: worker}\n")
	eventually(t, func() error { return admin.Get(ctx, key, &rb) })
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	setConfig(t, testConfig)
	waitReady(t, tn, metav1.ConditionFalse, ReasonProvisionerMismatch)
	if err := admin.Get(ctx, key, &rb); !apierrors.IsNotFound(err) {
		t.Fatalf("binding survived deployment withdrawal: %v", err)
	}
}
