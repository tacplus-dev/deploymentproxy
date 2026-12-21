package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	deploymentproxyv1 "github.com/tacplus-dev/deploymentproxy/api/v1"
)

func newTenantNamespace(namespace, name, tid string) *deploymentproxyv1.TenantNamespace {
	return &deploymentproxyv1.TenantNamespace{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       deploymentproxyv1.TenantNamespaceSpec{Tid: tid},
	}
}

func create(t *testing.T, obj client.Object) {
	t.Helper()
	if err := admin.Create(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

// waitReady waits for tn's Ready condition to have status and reason, and returns tn as it is then.
func waitReady(t *testing.T, tn *deploymentproxyv1.TenantNamespace, status metav1.ConditionStatus, reason string) *deploymentproxyv1.TenantNamespace {
	t.Helper()
	got := &deploymentproxyv1.TenantNamespace{}
	eventually(t, func() error {
		if err := admin.Get(context.Background(), client.ObjectKeyFromObject(tn), got); err != nil {
			return err
		}
		c := meta.FindStatusCondition(got.Status.Conditions, ReadyCondition)
		if c == nil || c.Status != status || c.Reason != reason || c.ObservedGeneration != got.Generation {
			return fmt.Errorf("%s: Ready is %+v, want %s/%s", tn.Name, c, status, reason)
		}
		return nil
	})
	return got
}

func getNamespace(name string) (*corev1.Namespace, error) {
	ns := &corev1.Namespace{}
	return ns, admin.Get(context.Background(), types.NamespacedName{Name: name}, ns)
}

// waitDeleting waits until namespace name is gone or being deleted. envtest runs no namespace controller,
// so a deleted namespace stays Terminating.
func waitDeleting(t *testing.T, name string) {
	t.Helper()
	eventually(t, func() error {
		ns, err := getNamespace(name)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ns.DeletionTimestamp == nil {
			return fmt.Errorf("namespace %s is not being deleted", name)
		}
		return nil
	})
}

// removeNamespace deletes namespace name completely, doing the namespace controller's part.
func removeNamespace(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	cs := kubernetes.NewForConfigOrDie(adminCfg)
	if err := cs.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ns.Spec.Finalizers = nil
	if _, err := cs.CoreV1().Namespaces().Finalize(ctx, ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Only this namespace: the controller may have recreated it already, and the new one must stay. A precondition
	// that no longer holds is a Conflict.
	err = cs.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(ns.UID))})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		t.Fatal(err)
	}
}

func TestTidValidatedByCRD(t *testing.T) {
	ctx := context.Background()
	deploymentNamespace(t, "tac-crd", "crd")
	for _, tid := range []string{"", "abc", "abcdefghi", "ABCDEFGH", "abcd-fgh", "abcd_fgh"} {
		err := admin.Create(ctx, newTenantNamespace("tac-crd", "bad", tid))
		if !apierrors.IsInvalid(err) {
			t.Errorf("tid %q: got %v, want Invalid", tid, err)
		}
	}

	tn := newTenantNamespace("tac-crd", "t", "a1b2c3d4")
	create(t, tn)
	tn.Spec.Tid = "a1b2c3d5"
	err := admin.Update(ctx, tn)
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "tid is immutable") {
		t.Fatalf("changing tid: got %v, want Invalid: tid is immutable", err)
	}
}

func TestReservedTids(t *testing.T) {
	deploymentNamespace(t, "tac-rsv", "rsv")

	refused := newTenantNamespace("tac-rsv", "unreserved", "00000003")
	create(t, refused)
	waitReady(t, refused, metav1.ConditionFalse, ReasonReservedTid)
	if _, err := getNamespace("tac-rsv-00000003"); !apierrors.IsNotFound(err) {
		t.Fatalf("tac-rsv-00000003: got %v, want NotFound", err)
	}

	people := newTenantNamespace("tac-rsv", "people", "00000001")
	create(t, people)
	got := waitReady(t, people, metav1.ConditionTrue, ReasonReady)
	if got.Status.Namespace != "tac-rsv-00000001" {
		t.Fatalf("status.namespace = %q", got.Status.Namespace)
	}
}

func TestDeploymentFromLabelNotName(t *testing.T) {
	// The parent's name says nothing; the label says the deployment is "alpha".
	deploymentNamespace(t, "tac-x-y", "alpha")
	tn := newTenantNamespace("tac-x-y", "t", "abcdefgh")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	if got.Status.Namespace != "tac-alpha-abcdefgh" {
		t.Fatalf("status.namespace = %q, want tac-alpha-abcdefgh", got.Status.Namespace)
	}
	ns, err := getNamespace("tac-alpha-abcdefgh")
	if err != nil {
		t.Fatal(err)
	}
	if ns.Labels[OwnerLabel] != "alpha" || ns.Labels[TidLabel] != "abcdefgh" {
		t.Fatalf("child labels = %v", ns.Labels)
	}
	if _, err := getNamespace("tac-x-y-abcdefgh"); !apierrors.IsNotFound(err) {
		t.Fatalf("tac-x-y-abcdefgh: got %v, want NotFound", err)
	}
}

func TestRefusedParents(t *testing.T) {
	deploymentNamespace(t, "no-label", "")
	unlabelled := newTenantNamespace("no-label", "t", "abcdefgh")
	create(t, unlabelled)
	waitReady(t, unlabelled, metav1.ConditionFalse, ReasonNotDeploymentNamespace)

	deploymentNamespace(t, "tac-badname", "Bad_Name")
	badLabel := newTenantNamespace("tac-badname", "t", "abcdefgh")
	create(t, badLabel)
	waitReady(t, badLabel, metav1.ConditionFalse, ReasonInvalidDeployment)

	// An operator asking from inside one of its tenant namespaces is refused, even if that namespace also
	// carries a deployment label.
	deploymentNamespace(t, "tac-gamma", "gamma")
	parent := newTenantNamespace("tac-gamma", "t", "abcdefgh")
	create(t, parent)
	waitReady(t, parent, metav1.ConditionTrue, ReasonReady)
	child, err := getNamespace("tac-gamma-abcdefgh")
	if err != nil {
		t.Fatal(err)
	}
	child.Labels[DeploymentLabel] = "gamma"
	if err := admin.Update(context.Background(), child); err != nil {
		t.Fatal(err)
	}
	nested := newTenantNamespace("tac-gamma-abcdefgh", "t", "zyxwvuts")
	create(t, nested)
	waitReady(t, nested, metav1.ConditionFalse, ReasonInTenantNamespace)

	for _, name := range []string{"no-label-abcdefgh", "tac--abcdefgh", "tac-gamma-zyxwvuts"} {
		if _, err := getNamespace(name); !apierrors.IsNotFound(err) {
			t.Errorf("%s: got %v, want NotFound", name, err)
		}
	}
}

func TestExistingNamespaceNotAdopted(t *testing.T) {
	ctx := context.Background()
	deploymentNamespace(t, "tac-beta", "beta")
	deploymentNamespace(t, "tac-beta-abcdefgh", "") // someone else's, same name
	other := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   "tac-beta-zyxwvuts",
		Labels: map[string]string{OwnerLabel: "notbeta", TidLabel: "zyxwvuts"},
	}}
	create(t, other) // deploymentproxy's label, another deployment

	for _, tid := range []string{"abcdefgh", "zyxwvuts"} {
		tn := newTenantNamespace("tac-beta", "t-"+tid, tid)
		create(t, tn)
		waitReady(t, tn, metav1.ConditionFalse, ReasonNamespaceConflict)
	}
	for name, wantOwner := range map[string]string{"tac-beta-abcdefgh": "", "tac-beta-zyxwvuts": "notbeta"} {
		consistently(t, func() error {
			ns, err := getNamespace(name)
			if err != nil {
				return err
			}
			if ns.Labels[OwnerLabel] != wantOwner {
				return fmt.Errorf("%s: owner label changed to %q", name, ns.Labels[OwnerLabel])
			}
			var rbs rbacv1.RoleBindingList
			if err := admin.List(ctx, &rbs, client.InNamespace(name)); err != nil {
				return err
			}
			if len(rbs.Items) != 0 {
				return fmt.Errorf("%s: deploymentproxy wrote RoleBindings into it", name)
			}
			return nil
		})
	}

	// Deleting a refused TenantNamespace leaves the namespace it was refused alone.
	if err := admin.Delete(ctx, newTenantNamespace("tac-beta", "t-abcdefgh", "abcdefgh")); err != nil {
		t.Fatal(err)
	}
	consistently(t, func() error {
		ns, err := getNamespace("tac-beta-abcdefgh")
		if err != nil {
			return err
		}
		if ns.DeletionTimestamp != nil {
			return fmt.Errorf("tac-beta-abcdefgh is being deleted")
		}
		return nil
	})
}

func TestSameTidTwiceRefused(t *testing.T) {
	deploymentNamespace(t, "tac-twice", "twice")
	first := newTenantNamespace("tac-twice", "first", "abcdefgh")
	create(t, first)
	waitReady(t, first, metav1.ConditionTrue, ReasonReady)
	second := newTenantNamespace("tac-twice", "second", "abcdefgh")
	create(t, second)
	waitReady(t, second, metav1.ConditionFalse, ReasonNamespaceConflict)

	if err := admin.Delete(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	consistently(t, func() error {
		ns, err := getNamespace("tac-twice-abcdefgh")
		if err != nil {
			return err
		}
		if ns.DeletionTimestamp != nil {
			return fmt.Errorf("deleting the refused duplicate deleted the first one's namespace")
		}
		return nil
	})
}

// checkDefaults returns an error unless namespace child of deployment (asked for from parent) has every
// default deploymentproxy gives it.
func checkDefaults(child, parent, deployment, pods string) error {
	ctx := context.Background()
	ns, err := getNamespace(child)
	if err != nil {
		return err
	}
	if ns.DeletionTimestamp != nil {
		return fmt.Errorf("%s is being deleted", child)
	}
	if ns.Labels[OwnerLabel] != deployment || ns.Labels[TidLabel] != child[len(child)-8:] {
		return fmt.Errorf("%s: labels %v", child, ns.Labels)
	}

	rb := &rbacv1.RoleBinding{}
	if err := admin.Get(ctx, types.NamespacedName{Namespace: child, Name: RoleBindingName}, rb); err != nil {
		return err
	}
	wantSubjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "operator", Namespace: parent}}
	if rb.RoleRef != (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "admin"}) ||
		fmt.Sprint(rb.Subjects) != fmt.Sprint(wantSubjects) {
		return fmt.Errorf("RoleBinding: roleRef %+v subjects %+v", rb.RoleRef, rb.Subjects)
	}
	// No readers configured for any deployment checked here: no reader binding.
	if err := admin.Get(ctx, types.NamespacedName{Namespace: child, Name: ReaderRoleBindingName}, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
		return fmt.Errorf("RoleBinding %s: got %v, want NotFound", ReaderRoleBindingName, err)
	}

	q := &corev1.ResourceQuota{}
	if err := admin.Get(ctx, types.NamespacedName{Namespace: child, Name: QuotaName}, q); err != nil {
		return err
	}
	for name, want := range map[corev1.ResourceName]string{
		corev1.ResourceServicesLoadBalancers: "0",
		corev1.ResourceServicesNodePorts:     "0",
		corev1.ResourcePods:                  pods,
	} {
		got, ok := q.Spec.Hard[name]
		if !ok || got.Cmp(resource.MustParse(want)) != 0 {
			return fmt.Errorf("quota %s = %s, want %s", name, got.String(), want)
		}
	}
	return nil
}

func TestDefaults(t *testing.T) {
	deploymentNamespace(t, "tac-delta", "delta")
	tn := newTenantNamespace("tac-delta", "t", "abcdefgh")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	eventually(t, func() error { return checkDefaults("tac-delta-abcdefgh", "tac-delta", "delta", "10") })

	// A deployment's quota override applies; the ban on load balancers and node ports still does.
	deploymentNamespace(t, "tac-big", "big")
	big := newTenantNamespace("tac-big", "t", "abcdefgh")
	create(t, big)
	waitReady(t, big, metav1.ConditionTrue, ReasonReady)
	eventually(t, func() error { return checkDefaults("tac-big-abcdefgh", "tac-big", "big", "100") })
}

func TestPutBack(t *testing.T) {
	ctx := context.Background()
	deploymentNamespace(t, "tac-eps", "eps")
	tn := newTenantNamespace("tac-eps", "t", "abcdefgh")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	child := "tac-eps-abcdefgh"
	eventually(t, func() error { return checkDefaults(child, "tac-eps", "eps", "10") })

	// Objects inside it, changed or deleted by hand.
	if err := admin.Delete(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: RoleBindingName}}); err != nil {
		t.Fatal(err)
	}
	q := &corev1.ResourceQuota{}
	if err := admin.Get(ctx, types.NamespacedName{Namespace: child, Name: QuotaName}, q); err != nil {
		t.Fatal(err)
	}
	q.Spec.Hard[corev1.ResourceServicesLoadBalancers] = resource.MustParse("5")
	q.Labels = nil // even unlabelled, it is still deploymentproxy's to put back
	if err := admin.Update(ctx, q); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error { return checkDefaults(child, "tac-eps", "eps", "10") })

	// The namespace's tid label changed by hand.
	ns, err := getNamespace(child)
	if err != nil {
		t.Fatal(err)
	}
	ns.Labels[TidLabel] = "changed0"
	if err := admin.Update(ctx, ns); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error { return checkDefaults(child, "tac-eps", "eps", "10") })

	// The namespace deleted by hand.
	oldUID := ns.UID
	removeNamespace(t, child)
	eventually(t, func() error {
		ns, err := getNamespace(child)
		if err != nil {
			return err
		}
		if ns.UID == oldUID {
			return fmt.Errorf("%s not recreated yet", child)
		}
		return checkDefaults(child, "tac-eps", "eps", "10")
	})
}

func TestDeletingObjectDeletesChild(t *testing.T) {
	deploymentNamespace(t, "tac-zeta", "zeta")
	tn := newTenantNamespace("tac-zeta", "t", "abcdefgh")
	keep := newTenantNamespace("tac-zeta", "keep", "zyxwvuts")
	create(t, tn)
	create(t, keep)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	waitReady(t, keep, metav1.ConditionTrue, ReasonReady)

	if err := admin.Delete(context.Background(), tn); err != nil {
		t.Fatal(err)
	}
	waitDeleting(t, "tac-zeta-abcdefgh")
	consistently(t, func() error { return checkDefaults("tac-zeta-zyxwvuts", "tac-zeta", "zeta", "10") })
}

func TestDeletingParentDeletesChildren(t *testing.T) {
	ctx := context.Background()
	deploymentNamespace(t, "tac-eta", "eta")
	deploymentNamespace(t, "tac-theta", "theta")
	var tns []*deploymentproxyv1.TenantNamespace
	for _, tid := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"} {
		tn := newTenantNamespace("tac-eta", "t-"+tid, tid)
		create(t, tn)
		tns = append(tns, tn)
	}
	other := newTenantNamespace("tac-theta", "t", "aaaaaaaa")
	create(t, other)
	for _, tn := range append(tns, other) {
		waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	}

	if err := admin.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tac-eta"}}); err != nil {
		t.Fatal(err)
	}
	for _, tid := range []string{"aaaaaaaa", "bbbbbbbb", "cccccccc"} {
		waitDeleting(t, "tac-eta-"+tid)
	}
	consistently(t, func() error { return checkDefaults("tac-theta-aaaaaaaa", "tac-theta", "theta", "10") })
}

func TestDeletingParentAfterItsObjects(t *testing.T) {
	// The namespace controller deletes a namespace's TenantNamespaces before the namespace itself; if
	// deploymentproxy missed those deletions (it was down), the children are still found and deleted.
	deploymentNamespace(t, "tac-iota", "iota")
	tn := newTenantNamespace("tac-iota", "t", "abcdefgh")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	removeNamespace(t, "tac-iota")
	waitDeleting(t, "tac-iota-abcdefgh")
}

// Identical request names and TIDs are valid in different deployments. Only the
// operator in each parent may manage its own request and child resources.
func TestOperatorSameTidAcrossDeployments(t *testing.T) {
	ctx := context.Background()
	const tid = "abcdefgh"
	type fleet struct {
		operator client.Client
		request  *deploymentproxyv1.TenantNamespace
		marker   *corev1.ConfigMap
	}
	provision := func(name string) fleet {
		t.Helper()
		parent := "tac-" + name
		deploymentNamespace(t, parent, name)
		if err := applyFile(ctx, admin, "../../config/deployment-namespace/operator.yaml", map[string]string{"${NAMESPACE}": parent}); err != nil {
			t.Fatal(err)
		}
		op, err := client.New(impersonate(adminCfg, parent, "operator"), client.Options{Scheme: scheme})
		if err != nil {
			t.Fatal(err)
		}
		req := newTenantNamespace(parent, tid, tid)
		if err := op.Create(ctx, req); err != nil {
			t.Fatal(err)
		}
		ready := waitReady(t, req, metav1.ConditionTrue, ReasonReady)
		child := parent + "-" + tid
		if ready.Status.Namespace != child {
			t.Fatalf("%s: got child %q, want %q", parent, ready.Status.Namespace, child)
		}
		eventually(t, func() error { return checkDefaults(child, parent, name, "10") })
		marker := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: "probe"},
			Data:       map[string]string{"deployment": name},
		}
		// The API server may still be observing the new child RoleBinding.
		eventually(t, func() error { return op.Create(ctx, marker) })
		return fleet{op, req, marker}
	}
	east, west := provision("east"), provision("west")
	checkIntact := func(f fleet) error {
		got := &corev1.ConfigMap{}
		if err := f.operator.Get(ctx, client.ObjectKeyFromObject(f.marker), got); err != nil {
			return err
		}
		name := f.marker.Data["deployment"]
		if got.UID != f.marker.UID || got.Data["deployment"] != name {
			return fmt.Errorf("%s marker changed", name)
		}
		return checkDefaults(f.marker.Namespace, f.request.Namespace, name, "10")
	}
	// Recheck the first child after the second request has reconciled.
	consistently(t, func() error {
		if err := checkIntact(east); err != nil {
			return err
		}
		return checkIntact(west)
	})
	checkForeign := func(op client.Client, other fleet) {
		t.Helper()
		if err := op.Get(ctx, client.ObjectKeyFromObject(other.request), &deploymentproxyv1.TenantNamespace{}); !apierrors.IsForbidden(err) {
			t.Fatalf("read request in %s: got %v, want Forbidden", other.request.Namespace, err)
		}
		if err := op.Delete(ctx, other.request); !apierrors.IsForbidden(err) {
			t.Fatalf("delete request in %s: got %v, want Forbidden", other.request.Namespace, err)
		}
		if err := op.Get(ctx, client.ObjectKeyFromObject(other.marker), &corev1.ConfigMap{}); !apierrors.IsForbidden(err) {
			t.Fatalf("read marker in %s: got %v, want Forbidden", other.marker.Namespace, err)
		}
		changed := other.marker.DeepCopy()
		changed.Data["deployment"] = "changed"
		if err := op.Update(ctx, changed); !apierrors.IsForbidden(err) {
			t.Fatalf("change marker in %s: got %v, want Forbidden", other.marker.Namespace, err)
		}
	}
	checkForeign(east.operator, west)
	checkForeign(west.operator, east)

	if err := east.operator.Delete(ctx, east.request); err != nil {
		t.Fatal(err)
	}
	waitDeleting(t, east.marker.Namespace)
	waitReady(t, west.request, metav1.ConditionTrue, ReasonReady)
	consistently(t, func() error { return checkIntact(west) })
}

func TestOperatorRBAC(t *testing.T) {
	ctx := context.Background()
	deploymentNamespace(t, "tac-kappa", "kappa")
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/operator.yaml", map[string]string{"${NAMESPACE}": "tac-kappa"}); err != nil {
		t.Fatal(err)
	}
	operator, err := client.New(impersonate(adminCfg, "tac-kappa", "operator"), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	other, err := client.New(impersonate(adminCfg, "tac-kappa", "gateway"), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	tn := newTenantNamespace("tac-kappa", "t", "abcdefgh")
	if err := operator.Create(ctx, tn); err != nil {
		t.Fatalf("operator creating in its own namespace: %v", err)
	}
	got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)

	// Only deploymentproxy writes status.
	got.Status.Namespace = "kube-system"
	if err := operator.Status().Update(ctx, got); !apierrors.IsForbidden(err) {
		t.Errorf("operator writing status: got %v, want Forbidden", err)
	}
	// Another service account of the deployment may not ask.
	if err := other.Create(ctx, newTenantNamespace("tac-kappa", "u", "zyxwvuts")); !apierrors.IsForbidden(err) {
		t.Errorf("another service account creating: got %v, want Forbidden", err)
	}
	// The operator cannot ask from inside its tenant namespace, nor from another deployment's.
	deploymentNamespace(t, "tac-lambda", "lambda")
	for _, ns := range []string{"tac-kappa-abcdefgh", "tac-lambda"} {
		if err := operator.Create(ctx, newTenantNamespace(ns, "t", "zyxwvuts")); !apierrors.IsForbidden(err) {
			t.Errorf("operator creating in %s: got %v, want Forbidden", ns, err)
		}
	}

	if err := operator.Delete(ctx, tn); err != nil {
		t.Fatalf("operator deleting: %v", err)
	}
	waitDeleting(t, "tac-kappa-abcdefgh")
}

// readers returns testConfig with readers configured for deployment rho.
func readers(subjects string) string {
	return testConfig + "readers:\n  deployments:\n    rho: " + subjects + "\n"
}

// checkReaders returns nil once child's reader RoleBinding binds deploymentproxy-tenant-reader to want.
func checkReaders(child string, want []rbacv1.Subject) error {
	rb := &rbacv1.RoleBinding{}
	if err := admin.Get(context.Background(), types.NamespacedName{Namespace: child, Name: ReaderRoleBindingName}, rb); err != nil {
		return err
	}
	if rb.RoleRef != (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "deploymentproxy-tenant-reader"}) ||
		fmt.Sprint(rb.Subjects) != fmt.Sprint(want) || rb.Labels[OwnerLabel] != "rho" {
		return fmt.Errorf("RoleBinding %s: roleRef %+v subjects %+v labels %v", ReaderRoleBindingName, rb.RoleRef, rb.Subjects, rb.Labels)
	}
	return nil
}

// TestDeployReaders: a deployment's configured readers (its deploy account) may read its tenant namespaces'
// pods, their logs and events, Deployments and StatefulSets (#65), and nothing else; the binding follows the
// config, and goes when it is dropped.
func TestDeployReaders(t *testing.T) {
	ctx := context.Background()
	const user = "rho-deploy@example.iam.gserviceaccount.com"
	setConfig(t, readers("[{kind: User, name: "+user+"}]"))
	deploymentNamespace(t, "tac-rho", "rho")
	tn := newTenantNamespace("tac-rho", "t", "abcdefgh")
	create(t, tn)
	waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	child := "tac-rho-abcdefgh"
	wantUser := []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: user}}
	eventually(t, func() error { return checkReaders(child, wantUser) })

	deploy, err := client.New(impersonateUser(adminCfg, user), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := deploy.List(ctx, &corev1.PodList{}, client.InNamespace(child)); err != nil {
		t.Errorf("reader listing pods in %s: %v", child, err)
	}
	if err := deploy.List(ctx, &corev1.EventList{}, client.InNamespace(child)); err != nil {
		t.Errorf("reader listing events in %s: %v", child, err)
	}
	if err := deploy.List(ctx, &appsv1.DeploymentList{}, client.InNamespace(child)); err != nil {
		t.Errorf("reader listing deployments in %s: %v", child, err)
	}
	if err := deploy.List(ctx, &appsv1.StatefulSetList{}, client.InNamespace(child)); err != nil {
		t.Errorf("reader listing statefulsets in %s: %v", child, err)
	}
	labels := map[string]string{"app": "reader-test"}
	workload := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: "reader-test"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}},
			},
		},
	}
	for what, err := range map[string]error{
		"creating a deployment":               deploy.Create(ctx, workload),
		"listing deployments of tac-rho":      deploy.List(ctx, &appsv1.DeploymentList{}, client.InNamespace("tac-rho")),
		"listing statefulsets of kube-system": deploy.List(ctx, &appsv1.StatefulSetList{}, client.InNamespace("kube-system")),
		"listing secrets":                     deploy.List(ctx, &corev1.SecretList{}, client.InNamespace(child)),
		"listing configmaps":                  deploy.List(ctx, &corev1.ConfigMapList{}, client.InNamespace(child)),
		"creating a pod":                      deploy.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: "p"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}),
		"listing pods of tac-rho":             deploy.List(ctx, &corev1.PodList{}, client.InNamespace("tac-rho")),
		"listing pods of kube-system":         deploy.List(ctx, &corev1.PodList{}, client.InNamespace("kube-system")),
	} {
		if !apierrors.IsForbidden(err) {
			t.Errorf("reader %s: got %v, want Forbidden", what, err)
		}
	}

	// The subjects follow the config.
	setConfig(t, readers("[{kind: Group, name: rho-oncall@example.com}]"))
	eventually(t, func() error {
		return checkReaders(child, []rbacv1.Subject{{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "rho-oncall@example.com"}})
	})

	// Deleted by hand, it is put back.
	if err := admin.Delete(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: child, Name: ReaderRoleBindingName}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		return checkReaders(child, []rbacv1.Subject{{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "rho-oncall@example.com"}})
	})

	// Readers dropped from the config: the binding goes, and the operator's stays.
	setConfig(t, testConfig)
	eventually(t, func() error { return checkDefaults(child, "tac-rho", "rho", "10") })
}
