package controller

import (
	"context"
	"encoding/json"
	"fmt"
	dp "github.com/tacplus-dev/deploymentproxy/api/v1"
	"github.com/tacplus-dev/deploymentproxy/internal/config"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
		if err := applyFile(ctx, admin, "../../config/deployment-namespace/kernel.yaml", map[string]string{"${NAMESPACE}": ns}); err != nil {
			t.Fatal(err)
		}
		consistently(t, func() error {
			latest := tn.DeepCopy()
			if err := admin.Get(ctx, client.ObjectKeyFromObject(tn), latest); err != nil {
				return err
			}
			if len(latest.Status.Conditions) != 1 || latest.Status.Conditions[0].Reason != "NamespaceBindingUnknown" || uidField(t, latest) != "" {
				return fmt.Errorf("lost create adopted or retried")
			}
			child, err := getNamespace(name)
			if !persist && apierrors.IsNotFound(err) {
				return nil
			}
			if !persist || err != nil || child.DeletionTimestamp != nil {
				return fmt.Errorf("ambiguous child changed %v", err)
			}
			return nil
		})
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
