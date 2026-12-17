package controller

import (
	"context"
	"encoding/json"
	"fmt"
	dp "github.com/tacplus-dev/deploymentproxy/api/v1"
	"github.com/tacplus-dev/deploymentproxy/internal/config"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"testing"
)

func uidField(t *testing.T, tn *dp.TenantNamespace) string {
	t.Helper()
	b, err := json.Marshal(tn.Status)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		UID string `json:"namespaceUID"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m.UID
}
func uidRequest(t *testing.T, fleet string) *dp.TenantNamespace {
	t.Helper()
	ctx := context.Background()
	setConfig(t, testConfig+"\nkernelDeployments: ["+fleet+"]\n")
	parent := "tac-" + fleet
	deploymentNamespace(t, parent, fleet)
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": parent}); err != nil {
		t.Fatal(err)
	}
	tn := newTenantNamespace(parent, "abc12345", "abc12345")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	ns, err := getNamespace(got.Status.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	if uidField(t, got) == "" || uidField(t, got) != string(ns.UID) {
		t.Fatal("child UID not pinned")
	}
	return got
}
func TestUIDBoundChildLostAndReplaced(t *testing.T) {
	got := uidRequest(t, "uidlost")
	child := got.Status.Namespace
	ns, err := getNamespace(child)
	if err != nil {
		t.Fatal(err)
	}
	removeNamespace(t, child)
	lost := waitReady(t, got, metav1.ConditionFalse, "NamespaceIdentityMismatch")
	if uidField(t, lost) != string(ns.UID) {
		t.Fatal("pin cleared")
	}
	if _, err := getNamespace(child); !apierrors.IsNotFound(err) {
		t.Fatalf("child recreated: %v", err)
	}
	other := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: child, Labels: ns.Labels, Annotations: ns.Annotations}}
	create(t, other)
	eventually(t, func() error {
		r := got.DeepCopy()
		if err := admin.Get(context.Background(), client.ObjectKeyFromObject(got), r); err != nil {
			return err
		}
		for _, c := range r.Status.Conditions {
			if c.Type == "Ready" && c.Status == metav1.ConditionFalse && c.Reason == "NamespaceIdentityMismatch" && c.Message == "bound namespace identity changed" && uidField(t, r) == string(ns.UID) {
				return nil
			}
		}
		return fmt.Errorf("replacement did not trigger distinct refusal")
	})
	current, err := getNamespace(child)
	if err != nil || current.UID != other.UID || current.DeletionTimestamp != nil {
		t.Fatal("replacement deleted")
	}
	// Its annotations name this request, but only the pinned UID authorizes deletion.
	if err := admin.Delete(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	waitGone(t, got)
	current, err = getNamespace(child)
	if err != nil || current.UID != other.UID || current.DeletionTimestamp != nil {
		t.Fatal("replacement deleted with the request")
	}
}

// noKernelGrant fails if namespace holds the Kernel readiness binding.
func noKernelGrant(namespace string) error {
	err := admin.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: kernelRole}, &rbacv1.RoleBinding{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return fmt.Errorf("kernel readiness binding in %s: %v", namespace, err)
}

// waitGone waits until tn no longer exists, its finalizer released.
func waitGone(t *testing.T, tn *dp.TenantNamespace) {
	t.Helper()
	eventually(t, func() error {
		err := admin.Get(context.Background(), client.ObjectKeyFromObject(tn), &dp.TenantNamespace{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("request %s still present: %v", tn.Name, err)
	})
}

// finishNamespace completes the deletion of namespace name, which must be terminating, doing the namespace controller's part.
func finishNamespace(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	cs := kubernetes.NewForConfigOrDie(adminCfg)
	ns, err := cs.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ns.DeletionTimestamp == nil {
		t.Fatalf("namespace %s is not being deleted", name)
	}
	ns.Spec.Finalizers = nil
	if _, err := cs.CoreV1().Namespaces().Finalize(ctx, ns, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = cs.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(ns.UID))})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
}

// Deleting a Kernel request deletes its child, by pinned UID, and holds the request until the child is gone.
func TestUIDChildDeletedWithRequest(t *testing.T) {
	got := uidRequest(t, "uiddelete")
	child := got.Status.Namespace
	if err := admin.Delete(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	waitDeleting(t, child)
	consistently(t, func() error {
		return admin.Get(context.Background(), client.ObjectKeyFromObject(got), &dp.TenantNamespace{})
	})
	finishNamespace(t, child)
	waitGone(t, got)
}

// Deleting the deployment namespace deletes its Kernel children and only then releases their requests.
func TestUIDChildDeletedWithParent(t *testing.T) {
	ctx := context.Background()
	got := uidRequest(t, "uidparent")
	child := got.Status.Namespace
	if err := admin.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: got.Namespace}}); err != nil {
		t.Fatal(err)
	}
	waitDeleting(t, child)
	held := func() error {
		latest := &dp.TenantNamespace{}
		if err := admin.Get(ctx, client.ObjectKeyFromObject(got), latest); err != nil {
			return err
		}
		if len(latest.Finalizers) == 0 {
			return fmt.Errorf("request released while its child exists")
		}
		return nil
	}
	consistently(t, held)
	finishNamespace(t, child)
	// envtest runs no namespace controller, so the request itself stays; its finalizer going is what lets the parent go.
	eventually(t, func() error {
		if held() == nil {
			return fmt.Errorf("request still held after its child is gone")
		}
		return nil
	})
}

// unknownRequest leaves a request of fleet with an unconfirmed create: a lost reply, the child created if persist.
// No request binding is installed, so the controller cannot resume it.
func unknownRequest(t *testing.T, fleet string, persist bool) (*dp.TenantNamespace, string) {
	t.Helper()
	ns := "tac-" + fleet
	deploymentNamespace(t, ns, fleet)
	setConfig(t, testConfig+"\nkernelDeployments: ["+fleet+"]\n")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	name := ns + "-" + tn.Spec.Tid
	r := &Reconciler{Client: &lostCreateReply{Client: admin, persist: persist}, APIReader: admin}
	if err := r.bindKernelChild(context.Background(), got, name, fleet); err == nil {
		t.Fatal("create interruption not reported")
	}
	return waitReady(t, tn, metav1.ConditionFalse, "NamespaceBindingUnknown"), name
}

// Deleting a request whose create was never confirmed, or its deployment namespace, deletes the child it created,
// found by its request UID.
func TestUIDUnknownChildDeleted(t *testing.T) {
	ctx := context.Background()
	for i, c := range []struct{ parent, persist bool }{{false, true}, {true, true}, {false, false}, {true, false}} {
		tn, name := unknownRequest(t, fmt.Sprintf("ambigdel%d", i), c.persist)
		var victim client.Object = tn
		if c.parent {
			victim = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tn.Namespace}}
		}
		if err := admin.Delete(ctx, victim); err != nil {
			t.Fatal(err)
		}
		if c.persist {
			waitDeleting(t, name)
			finishNamespace(t, name)
		}
		eventually(t, func() error {
			latest := &dp.TenantNamespace{}
			err := admin.Get(ctx, client.ObjectKeyFromObject(tn), latest)
			if apierrors.IsNotFound(err) || (err == nil && len(latest.Finalizers) == 0) {
				return nil
			}
			return fmt.Errorf("request still held: %v", err)
		})
	}
}

// While its intent cannot be resumed, a request is retried on a timer, not through error backoff, and keeps its intent.
func TestUIDUnknownRetried(t *testing.T) {
	ctx := context.Background()
	tn, name := unknownRequest(t, "ambigretry", false)
	r := Reconciler{Client: admin, APIReader: admin, Config: func() (*config.Config, error) { return currentConfig.Load(), nil }}
	res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(tn)})
	if err != nil || res.RequeueAfter <= 0 {
		t.Fatalf("unresolved request: result %+v, error %v", res, err)
	}
	if got := waitReady(t, tn, metav1.ConditionFalse, "NamespaceBindingUnknown"); got.Status.Namespace != name || uidField(t, got) != "" {
		t.Fatalf("intent changed: %+v", got.Status)
	}
}

// A pinned UID alone never authorizes deletion, as status could be pointed at any namespace: the namespace must also
// carry this request's metadata. Without it the request is held, not released, so no child is left behind unseen.
func TestUIDPinnedDeleteNeedsOwnership(t *testing.T) {
	ctx := context.Background()
	got := uidRequest(t, "uidstatus")
	deploymentNamespace(t, "uidvictim", "")
	victim, err := getNamespace("uidvictim")
	if err != nil {
		t.Fatal(err)
	}
	child := got.Status.Namespace
	got.Status.Namespace, got.Status.NamespaceUID = victim.Name, victim.UID
	if err := admin.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := admin.Delete(ctx, got); err != nil {
		t.Fatal(err)
	}
	consistently(t, func() error {
		now, err := getNamespace(victim.Name)
		if err != nil || now.UID != victim.UID || now.DeletionTimestamp != nil {
			return fmt.Errorf("unowned namespace deleted through status: %v", err)
		}
		return admin.Get(ctx, client.ObjectKeyFromObject(got), &dp.TenantNamespace{})
	})
	if _, err := getNamespace(child); err != nil {
		t.Fatal(err)
	}
}

// A pass resumes from the steps between intent and Ready that a crash can leave: the finalizer stored without the
// intent, and the UID pinned without the request's objects or Ready.
func TestUIDResumesIntermediateSteps(t *testing.T) {
	ctx := context.Background()
	const fleet = "uidsteps"
	ns := "tac-" + fleet
	deploymentNamespace(t, ns, fleet)
	setConfig(t, testConfig+"\nkernelDeployments: ["+fleet+"]\n")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	got.Finalizers = []string{kernelChildFinalizer}
	if err := admin.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	bound := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	child, err := getNamespace(bound.Status.Namespace)
	if err != nil || uidField(t, bound) != string(child.UID) {
		t.Fatalf("not resumed after the finalizer: %v %+v", err, bound.Status)
	}
	if err := admin.Delete(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: child.Name, Name: kernelRole}}); err != nil {
		t.Fatal(err)
	}
	meta.SetStatusCondition(&bound.Status.Conditions, metav1.Condition{Type: ReadyCondition, Status: metav1.ConditionFalse, Reason: ReasonPending, ObservedGeneration: bound.Generation, Message: "namespace identity confirmed"})
	if err := admin.Status().Update(ctx, bound); err != nil {
		t.Fatal(err)
	}
	again := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	if uidField(t, again) != string(child.UID) {
		t.Fatal("pin changed")
	}
	eventually(t, func() error {
		return admin.Get(ctx, client.ObjectKey{Namespace: child.Name, Name: kernelRole}, &rbacv1.RoleBinding{})
	})
}

// Deleting a request whose create was never confirmed leaves another namespace of that name alone.
func TestUIDUnknownForeignKeptOnDelete(t *testing.T) {
	ctx := context.Background()
	tn, name := unknownRequest(t, "ambiguouskeep", false)
	foreign := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{OwnerLabel: "ambiguouskeep", TidLabel: tn.Spec.Tid},
		Annotations: map[string]string{OwnerAnnotation: tn.Namespace + "/" + tn.Name, provisionerAnnotation: "kernel", requestUIDAnnotation: "another-request"}}}
	create(t, foreign)
	if err := admin.Delete(ctx, tn); err != nil {
		t.Fatal(err)
	}
	waitGone(t, tn)
	now, err := getNamespace(name)
	if err != nil || now.UID != foreign.UID || now.DeletionTimestamp != nil {
		t.Fatalf("foreign namespace deleted with the request: %v", err)
	}
}

func TestUIDLegacyRecreates(t *testing.T) {
	const ns = "tac-uidlegacy"
	deploymentNamespace(t, ns, "uidlegacy")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	if uidField(t, got) != "" {
		t.Fatal("legacy pinned")
	}
	orig, err := getNamespace(got.Status.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	removeNamespace(t, orig.Name)
	eventually(t, func() error {
		n, err := getNamespace(orig.Name)
		if err != nil {
			return err
		}
		if n.UID == orig.UID {
			return fmt.Errorf("old child")
		}
		return nil
	})
}

func TestUIDPreexistingChildRefused(t *testing.T) {
	const ns = "tac-preuid"
	const tid = "abc12345"
	setConfig(t, testConfig+"\nkernelDeployments: [preuid]\n")
	deploymentNamespace(t, ns, "preuid")
	if err := applyFile(context.Background(), admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	existing := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns + "-" + tid, Labels: map[string]string{OwnerLabel: "preuid", TidLabel: tid}, Annotations: map[string]string{OwnerAnnotation: ns + "/" + tid, provisionerAnnotation: "kernel"}}}
	create(t, existing)
	tn := newTenantNamespace(ns, tid, tid)
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionFalse, "NamespaceIdentityMismatch")
	if uidField(t, got) != "" {
		t.Fatal("previous child adopted")
	}
	if err := admin.Delete(context.Background(), tn); err != nil {
		t.Fatal(err)
	}
	consistently(t, func() error {
		now, err := getNamespace(existing.Name)
		if err != nil {
			return err
		}
		if now.DeletionTimestamp != nil || now.UID != existing.UID {
			return fmt.Errorf("unowned child deleted")
		}
		return nil
	})
}

func TestUIDPinSurvivesOwnerMismatch(t *testing.T) {
	got := uidRequest(t, "uidrename")
	parent, err := getNamespace(got.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	setConfig(t, testConfig+"\nkernelDeployments: [uidrename, uidmoved]\n")
	parent.Labels[DeploymentLabel] = "uidmoved"
	if err := admin.Update(context.Background(), parent); err != nil {
		t.Fatal(err)
	}
	changed := waitReady(t, got, metav1.ConditionFalse, "NamespaceIdentityMismatch")
	if uidField(t, got) != uidField(t, changed) {
		t.Fatal("pin cleared")
	}
	if _, err := getNamespace("tac-uidmoved-abc12345"); !apierrors.IsNotFound(err) {
		t.Fatalf("replacement created: %v", err)
	}
	ns, err := getNamespace(got.Status.Namespace)
	if err != nil || ns.DeletionTimestamp != nil {
		t.Fatal("original child deleted")
	}
}

type lostCreateReply struct {
	client.Client
	attempts int
	persist  bool
	conflict *dp.TenantNamespace
}

func (c *lostCreateReply) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	c.attempts++
	if c.persist {
		if err := c.Client.Create(ctx, obj, opts...); err != nil {
			return err
		}
	}
	if c.conflict != nil {
		latest := &dp.TenantNamespace{}
		if err := c.Client.Get(ctx, client.ObjectKeyFromObject(c.conflict), latest); err != nil {
			return err
		}
		latest.Annotations = map[string]string{"example.invalid/revision": "2"}
		return c.Client.Update(ctx, latest)
	}
	return fmt.Errorf("lost create reply")
}
func TestUIDUnknownOutcome(t *testing.T) {
	for i, persist := range []bool{false, true, true} {
		ctx := context.Background()
		fleet := fmt.Sprintf("ambiguous%d", i)
		ns := "tac-" + fleet
		deploymentNamespace(t, ns, fleet)
		setConfig(t, testConfig+"\nkernelDeployments: ["+fleet+"]\n")
		tn := newTenantNamespace(ns, "abc12345", "abc12345")
		create(t, tn)
		got := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
		c := &lostCreateReply{Client: admin, persist: persist}
		if i == 2 {
			c.conflict = got
		}
		r := &Reconciler{Client: c, APIReader: admin}
		name := ns + "-" + tn.Spec.Tid
		if err := r.bindKernelChild(ctx, got, name, fleet); err == nil || c.attempts != 1 || (i == 2 && !apierrors.IsConflict(err)) {
			t.Fatalf("create interruption: %v", err)
		}
		waitReady(t, tn, metav1.ConditionFalse, "NamespaceBindingUnknown")
		var first types.UID
		if persist {
			child, err := getNamespace(name)
			if err != nil {
				t.Fatal(err)
			}
			first = child.UID
		}
		// The binding becomes valid only now: until then recovery must neither adopt, create nor give up.
		consistently(t, func() error {
			latest := tn.DeepCopy()
			if err := admin.Get(ctx, client.ObjectKeyFromObject(tn), latest); err != nil {
				return err
			}
			if c := meta.FindStatusCondition(latest.Status.Conditions, ReadyCondition); c == nil || c.Reason != "NamespaceBindingUnknown" || uidField(t, latest) != "" || latest.Status.Namespace != name {
				return fmt.Errorf("intent lost before the request binding was valid: %+v", latest.Status)
			}
			if _, err := getNamespace(name); persist != (err == nil) {
				return fmt.Errorf("child changed before the request binding was valid: %v", err)
			}
			return nil
		})
		if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
			t.Fatal(err)
		}
		// Recovery resumes from the recorded intent: it creates the missing child, or pins the one this request created.
		bound := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
		child, err := getNamespace(name)
		if err != nil {
			t.Fatal(err)
		}
		if uidField(t, bound) != string(child.UID) || bound.Status.Namespace != name || (persist && child.UID != first) {
			t.Fatalf("recovered binding %+v, child %s (first %s)", bound.Status, child.UID, first)
		}
		if child.Annotations[requestUIDAnnotation] != string(bound.UID) {
			t.Fatal("child not tied to its request")
		}
	}
}

// An unconfirmed intent never adopts a namespace another request created under the same name, and resumes once it is gone.
func TestUIDUnknownForeignNotAdopted(t *testing.T) {
	ctx := context.Background()
	const fleet = "ambiguousforeign"
	ns := "tac-" + fleet
	deploymentNamespace(t, ns, fleet)
	setConfig(t, testConfig+"\nkernelDeployments: ["+fleet+"]\n")
	tn := newTenantNamespace(ns, "abc12345", "abc12345")
	create(t, tn)
	got := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	name := ns + "-" + tn.Spec.Tid
	r := &Reconciler{Client: &lostCreateReply{Client: admin}, APIReader: admin}
	if err := r.bindKernelChild(ctx, got, name, fleet); err == nil {
		t.Fatal("create interruption not reported")
	}
	waitReady(t, tn, metav1.ConditionFalse, "NamespaceBindingUnknown")
	foreign := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{OwnerLabel: fleet, TidLabel: tn.Spec.Tid},
		Annotations: map[string]string{OwnerAnnotation: ns + "/" + tn.Name, provisionerAnnotation: "kernel", requestUIDAnnotation: "another-request"}}}
	create(t, foreign)
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
		t.Fatal(err)
	}
	consistently(t, func() error {
		latest := tn.DeepCopy()
		if err := admin.Get(ctx, client.ObjectKeyFromObject(tn), latest); err != nil {
			return err
		}
		if c := meta.FindStatusCondition(latest.Status.Conditions, ReadyCondition); c == nil || c.Reason != "NamespaceBindingUnknown" || uidField(t, latest) != "" {
			return fmt.Errorf("foreign namespace adopted or intent lost: %+v", latest.Status)
		}
		now, err := getNamespace(name)
		if err != nil || now.UID != foreign.UID || now.DeletionTimestamp != nil {
			return fmt.Errorf("foreign namespace changed: %v", err)
		}
		return noKernelGrant(name)
	})
	removeNamespace(t, name)
	bound := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	child, err := getNamespace(name)
	if err != nil || child.UID == foreign.UID || uidField(t, bound) != string(child.UID) || child.Annotations[requestUIDAnnotation] != string(bound.UID) {
		t.Fatalf("not resumed after the foreign namespace went: %v %+v", err, bound.Status)
	}
}

func TestUIDFormerLegacyNeverFresh(t *testing.T) {
	const parent = "tac-uidformer"
	ctx := context.Background()
	deploymentNamespace(t, parent, "uidformer")
	tn := newTenantNamespace(parent, "abc12345", "abc12345")
	create(t, tn)
	legacy := waitReady(t, tn, metav1.ConditionTrue, ReasonReady)
	if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": parent}); err != nil {
		t.Fatal(err)
	}
	setConfig(t, testConfig+"\nkernelDeployments: [uidformer]\n")
	held := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	if held.Status.Namespace != legacy.Status.Namespace {
		t.Fatal("former child name lost")
	}
	removeNamespace(t, legacy.Status.Namespace)
	// Force a post-loss pass against the live envtest API instead of relying on a quiet watch.
	if _, err := getNamespace(legacy.Status.Namespace); !apierrors.IsNotFound(err) {
		t.Fatalf("expected absent legacy child, got %v", err)
	}
	r := Reconciler{Client: admin, APIReader: admin, Config: func() (*config.Config, error) { return currentConfig.Load(), nil }}
	if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(tn)}); err != nil {
		t.Fatal(err)
	}
	after := waitReady(t, tn, metav1.ConditionFalse, "ProvisionerMismatch")
	if after.Status.Namespace != legacy.Status.Namespace || uidField(t, after) != "" {
		t.Fatal("lost original name after explicit reconciliation")
	}
	consistently(t, func() error {
		if _, err := getNamespace(legacy.Status.Namespace); !apierrors.IsNotFound(err) {
			return fmt.Errorf("recreated former deployment child: %v", err)
		}
		return nil
	})
}
