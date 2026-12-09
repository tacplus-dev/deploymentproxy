package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	deploymentproxyv1 "github.com/tacplus-dev/deploymentproxy/api/v1"
	"github.com/tacplus-dev/deploymentproxy/internal/config"
)

// The tests here drive the PodFault reconciler directly on a fake client (#64): the namespace's scope changes
// mid-fault, the clock jumps, and the controller stops between two of its writes, none of which the envtest suite
// can time.

// revertRig is one deployment namespace tac-x with a pod web-0 and a Failure PodFault on it.
type revertRig struct {
	t *testing.T
	// raw is the test's own view; the reconciler's client counts and fails its requests.
	raw client.Client
	r   *PodFaultReconciler
	cfg *config.Config
	now time.Time
	pf  types.NamespacedName
	pod types.NamespacedName
	// podCalls counts the reconciler's requests on pods, reads and writes.
	podCalls int
	// fail, if set, is asked before each of the reconciler's pod requests (verb get, list, patch, update, delete)
	// and status patches (verb status); an error it returns is the request's.
	fail func(verb string) error
}

func newRevertRig(t *testing.T) *revertRig {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := deploymentproxyv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tac-x", Labels: map[string]string{DeploymentLabel: "x"}}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tac-x", Name: "web-0", UID: "pod-uid-1"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "example.com/app:1"}}},
	}
	pf := newPodFault("tac-x", "fail", deploymentproxyv1.PodFailure, deploymentproxyv1.PodTarget{Pod: "web-0"}, "30s")
	pf.UID = "pf-uid-1"
	g := &revertRig{
		t:   t,
		raw: fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&deploymentproxyv1.PodFault{}).WithObjects(ns, pod, pf).Build(),
		cfg: &config.Config{Chaos: config.Chaos{FailureImage: config.DefaultFailureImage}},
		now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		pf:  client.ObjectKeyFromObject(pf),
		pod: client.ObjectKeyFromObject(pod),
	}
	onPod := func(verb string, obj runtime.Object) error {
		switch obj.(type) {
		case *corev1.Pod, *corev1.PodList:
			g.podCalls++
			if g.fail != nil {
				return g.fail(verb)
			}
		}
		return nil
	}
	c := interceptor.NewClient(g.raw.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := onPod("get", obj); err != nil {
				return err
			}
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := onPod("list", list); err != nil {
				return err
			}
			return c.List(ctx, list, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if err := onPod("patch", obj); err != nil {
				return err
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if err := onPod("update", obj); err != nil {
				return err
			}
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if err := onPod("delete", obj); err != nil {
				return err
			}
			return c.Delete(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if g.fail != nil {
				if err := g.fail("status"); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	g.r = &PodFaultReconciler{
		Client:    c,
		APIReader: c,
		Config:    func() (*config.Config, error) { return g.cfg, nil },
		Now:       func() time.Time { return g.now },
	}
	return g
}

// stopped is the error of a request the controller never made: it stopped (crashed) before it.
var stopped = apierrors.NewServiceUnavailable("the controller stopped here")

func (g *revertRig) reconcile() (reconcile.Result, error) {
	g.t.Helper()
	return g.r.Reconcile(context.Background(), reconcile.Request{NamespacedName: g.pf})
}

func (g *revertRig) mustReconcile() reconcile.Result {
	g.t.Helper()
	res, err := g.reconcile()
	if err != nil {
		g.t.Fatalf("reconcile: %v", err)
	}
	return res
}

// podFault returns the PodFault, or nil if it is gone.
func (g *revertRig) podFault() *deploymentproxyv1.PodFault {
	g.t.Helper()
	pf := &deploymentproxyv1.PodFault{}
	if err := g.raw.Get(context.Background(), g.pf, pf); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		g.t.Fatal(err)
	}
	return pf
}

func (g *revertRig) getPod() *corev1.Pod {
	g.t.Helper()
	p := &corev1.Pod{}
	if err := g.raw.Get(context.Background(), g.pod, p); err != nil {
		g.t.Fatal(err)
	}
	return p
}

func (g *revertRig) reverted() *metav1.Condition {
	g.t.Helper()
	pf := g.podFault()
	if pf == nil {
		g.t.Fatal("the PodFault is gone")
	}
	return meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition)
}

// wantReverted fails the test unless the Reverted condition has status and reason.
func (g *revertRig) wantReverted(status metav1.ConditionStatus, reason string) {
	g.t.Helper()
	if c := g.reverted(); c == nil || c.Status != status || c.Reason != reason {
		g.t.Fatalf("Reverted = %+v, want %s/%s", c, status, reason)
	}
}

// applied reconciles the PodFault until its Failure is applied, and checks the pod holds the failure image.
func (g *revertRig) applied() *deploymentproxyv1.PodFault {
	g.t.Helper()
	for range 3 {
		g.mustReconcile()
	}
	pf := g.podFault()
	if c := meta.FindStatusCondition(pf.Status.Conditions, AppliedCondition); c == nil || c.Status != metav1.ConditionTrue {
		g.t.Fatalf("Applied = %+v, want True", c)
	}
	g.wantFailed()
	return pf
}

func (g *revertRig) wantFailed() {
	g.t.Helper()
	p := g.getPod()
	if p.UID != "pod-uid-1" || p.Spec.Containers[0].Image != config.DefaultFailureImage || p.Labels[PodFaultLabel] != "pf-uid-1" {
		g.t.Fatalf("pod %s (uid %s) has image %s and %s=%q, want the failure image held by pf-uid-1", p.Name, p.UID, p.Spec.Containers[0].Image, PodFaultLabel, p.Labels[PodFaultLabel])
	}
}

// wantRestored fails the test unless the pod with the recorded UID has its own image and no mark of a fault.
func (g *revertRig) wantRestored() {
	g.t.Helper()
	p := g.getPod()
	if _, held := p.Labels[PodFaultLabel]; p.UID != "pod-uid-1" || p.Spec.Containers[0].Image != "example.com/app:1" || held || p.Annotations[PodFaultAnnotation] != "" {
		g.t.Fatalf("pod %s (uid %s) has image %s, labels %v, annotations %v: want example.com/app:1 and unmarked", p.Name, p.UID, p.Spec.Containers[0].Image, p.Labels, p.Annotations)
	}
}

func (g *revertRig) exclude() { g.cfg.Chaos.ExcludedNamespaces = []string{"tac-x"} }

func (g *revertRig) include() {
	g.cfg.Chaos.ExcludedNamespaces = slices.DeleteFunc(g.cfg.Chaos.ExcludedNamespaces, func(n string) bool { return n == "tac-x" })
}

func (g *revertRig) expire(pf *deploymentproxyv1.PodFault) {
	g.now = pf.Status.EndTime.Add(time.Second)
}

func (g *revertRig) delete() {
	g.t.Helper()
	if err := g.raw.Delete(context.Background(), g.podFault()); err != nil {
		g.t.Fatal(err)
	}
}

// wantRetried fails the test unless a reconcile asks to be run again while the scope refuses.
func (g *revertRig) wantRetried(res reconcile.Result) {
	g.t.Helper()
	if res.RequeueAfter != scopeRetry {
		g.t.Fatalf("result %+v, want RequeueAfter %s", res, scopeRetry)
	}
}

// The issue's reproduction: the target namespace is excluded while the Failure is active. At the end the pod still
// runs the failure image, so the PodFault must not say Reverted; it says why, retries, and reverts the same pod with
// the recorded images once the namespace is in scope again.
func TestPodFailureExcludedMidFaultNotReverted(t *testing.T) {
	g := newRevertRig(t)
	pf := g.applied()
	g.exclude()
	g.expire(pf)
	for range 2 {
		g.wantRetried(g.mustReconcile())
		g.wantReverted(metav1.ConditionFalse, ReasonExcludedNamespace)
		g.wantFailed()
	}
	g.include()
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonExpired)
	g.wantRestored()
}

// The same when the scope labels change: the deployment namespace loses its deployment label mid-fault.
func TestPodFailureScopeLabelsChangedMidFault(t *testing.T) {
	ctx := context.Background()
	g := newRevertRig(t)
	pf := g.applied()
	ns := &corev1.Namespace{}
	if err := g.raw.Get(ctx, types.NamespacedName{Name: "tac-x"}, ns); err != nil {
		t.Fatal(err)
	}
	delete(ns.Labels, DeploymentLabel)
	if err := g.raw.Update(ctx, ns); err != nil {
		t.Fatal(err)
	}
	g.expire(pf)
	g.wantRetried(g.mustReconcile())
	g.wantReverted(metav1.ConditionFalse, ReasonNotDeploymentNamespace)
	g.wantFailed()

	ns.Labels = map[string]string{DeploymentLabel: "x"}
	if err := g.raw.Update(ctx, ns); err != nil {
		t.Fatal(err)
	}
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonExpired)
	g.wantRestored()
}

// Deleted while out of scope, a Failure that patched its pod holds its PodFault, says why, and lets it go once the
// pod is put back.
func TestPodFailureDeletedOutOfScopeHeldUntilRestored(t *testing.T) {
	g := newRevertRig(t)
	g.applied()
	g.exclude()
	g.delete()
	for range 2 {
		g.wantRetried(g.mustReconcile())
		g.wantReverted(metav1.ConditionFalse, ReasonExcludedNamespace)
		g.wantFailed()
	}
	g.include()
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("the PodFault is still there after its pod was put back")
	}
	g.wantRestored()
}

// Out of scope, neither the revert at the end nor the one on delete reads or writes the pod, and what the status
// says is the same whether the pod is still there or not: the requester learns nothing of it.
func TestPodFailureOutOfScopeReadsNoPod(t *testing.T) {
	status := func(podDeleted bool) (metav1.Condition, reconcile.Result) {
		g := newRevertRig(t)
		pf := g.applied()
		g.exclude()
		if podDeleted {
			if err := g.raw.Delete(context.Background(), g.getPod()); err != nil {
				t.Fatal(err)
			}
		}
		g.podCalls = 0
		g.expire(pf)
		res := g.mustReconcile()
		c := *g.reverted()
		g.delete()
		g.mustReconcile()
		if g.podFault() == nil {
			t.Fatalf("pod deleted %v: the PodFault went while its revert was refused", podDeleted)
		}
		if d := *g.reverted(); d.Reason != c.Reason || d.Message != c.Message {
			t.Errorf("pod deleted %v: Reverted on delete %+v, at the end %+v", podDeleted, d, c)
		}
		if g.podCalls != 0 {
			t.Errorf("pod deleted %v: %d pod requests out of scope, want none", podDeleted, g.podCalls)
		}
		c.LastTransitionTime = metav1.Time{}
		return c, res
	}
	there, thereRes := status(false)
	gone, goneRes := status(true)
	if there != gone || thereRes != goneRes {
		t.Errorf("out of scope, the status tells the pod's existence: pod there %+v %+v, pod gone %+v %+v", there, thereRes, gone, goneRes)
	}
}

// The controller records the pod it chose (its UID and images) before it acts on it. Stopped after that and before
// the pod is marked for a revert, the fault never patched the pod: deleted out of scope, the PodFault goes at once,
// reading neither the pod nor the scope.
func TestPodFailureNeverAppliedDeletedOutOfScope(t *testing.T) {
	g := newRevertRig(t)
	gets := 0
	g.fail = func(verb string) error {
		if verb == "get" {
			if gets++; gets == 2 { // the first chooses the pod; the second reads it to patch it
				return stopped
			}
		}
		return nil
	}
	if _, err := g.reconcile(); err == nil {
		t.Fatal("reconcile did not stop")
	}
	g.fail = nil
	if pf := g.podFault(); pf.Status.PodUID != "pod-uid-1" || meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition) != nil {
		t.Fatalf("status %+v, want the pod recorded and no Reverted", pf.Status)
	}
	g.exclude()
	g.delete()
	g.podCalls = 0
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("deleting a PodFault that never patched its pod is held while out of scope")
	}
	if g.podCalls != 0 {
		t.Errorf("%d pod requests out of scope, want none", g.podCalls)
	}
	g.wantRestored() // never touched
}

// Stopped after recording the revert and before the patch: whether the pod was patched is unknown until it is read,
// which waits for the scope. Back in scope, the pod is found unpatched and left alone, and the PodFault goes.
func TestPodFailureStoppedBeforePatchDeletedOutOfScope(t *testing.T) {
	g := newRevertRig(t)
	g.fail = func(verb string) error {
		if verb == "patch" {
			return stopped
		}
		return nil
	}
	if _, err := g.reconcile(); err == nil {
		t.Fatal("reconcile did not stop")
	}
	g.fail = nil
	g.wantReverted(metav1.ConditionFalse, ReasonApplying)
	g.exclude()
	g.delete()
	g.podCalls = 0
	g.wantRetried(g.mustReconcile())
	g.wantReverted(metav1.ConditionFalse, ReasonExcludedNamespace)
	if g.podCalls != 0 {
		t.Errorf("%d pod requests out of scope, want none", g.podCalls)
	}
	g.include()
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("the PodFault is still there in scope")
	}
	g.wantRestored() // never touched
}

// patchedNotRecorded stops the controller after it patched the pod and before it recorded Applied.
func patchedNotRecorded(t *testing.T, g *revertRig) {
	t.Helper()
	patched := false
	g.fail = func(verb string) error {
		switch {
		case verb == "patch":
			patched = true
		case verb == "status" && patched:
			return stopped
		}
		return nil
	}
	if _, err := g.reconcile(); err == nil {
		t.Fatal("reconcile did not stop")
	}
	g.fail = nil
	g.wantFailed()
	g.wantReverted(metav1.ConditionFalse, ReasonApplying)
}

// Stopped after the patch and before Applied is recorded, then deleted out of scope: held until back in scope,
// then put back.
func TestPodFailureStoppedAfterPatchDeletedOutOfScope(t *testing.T) {
	g := newRevertRig(t)
	patchedNotRecorded(t, g)
	g.exclude()
	g.delete()
	g.wantRetried(g.mustReconcile())
	g.wantReverted(metav1.ConditionFalse, ReasonExcludedNamespace)
	g.wantFailed()
	g.include()
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("the PodFault is still there after its pod was put back")
	}
	g.wantRestored()
}

// Stopped after the patch, the retry is refused (out of scope): the fault is not applied, and the pod it may have
// patched is put back once in scope, never reported Reverted before.
func TestPodFailureStoppedAfterPatchRetryRefused(t *testing.T) {
	g := newRevertRig(t)
	patchedNotRecorded(t, g)
	g.exclude()
	g.wantRetried(g.mustReconcile())
	pf := g.podFault()
	if c := meta.FindStatusCondition(pf.Status.Conditions, AppliedCondition); c.Status != metav1.ConditionFalse || c.Reason != ReasonExcludedNamespace {
		t.Fatalf("Applied = %+v, want False/%s", c, ReasonExcludedNamespace)
	}
	g.wantReverted(metav1.ConditionFalse, ReasonExcludedNamespace)
	g.wantFailed()
	g.include()
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonNotApplied)
	g.wantRestored()
}

// falselyReverted records what versions before #64 wrote when the scope refused the revert at the end: Reverted
// True, reason Expired, the pod still failed.
func falselyReverted(t *testing.T, g *revertRig) {
	t.Helper()
	pf := g.applied()
	before := pf.DeepCopy()
	setCondition(pf, RevertedCondition, metav1.ConditionTrue, ReasonExpired, "the pod's images are put back")
	if err := g.raw.Status().Patch(context.Background(), pf, client.MergeFrom(before)); err != nil {
		t.Fatal(err)
	}
	g.expire(pf)
}

// A PodFault already recorded Reverted without a revert keeps its originalImages: back in scope, a reconcile puts
// them back on the recorded pod that still carries its label. Out of scope it reads nothing.
func TestPodFailureFalselyRevertedRepaired(t *testing.T) {
	g := newRevertRig(t)
	falselyReverted(t, g)
	g.exclude()
	g.podCalls = 0
	g.mustReconcile()
	if g.podCalls != 0 {
		t.Errorf("%d pod requests out of scope, want none", g.podCalls)
	}
	g.wantFailed()
	g.include()
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonExpired)
	g.wantRestored()
	g.mustReconcile() // idempotent
	g.wantRestored()
}

// Deleted, the same is repaired in scope; out of scope the PodFault goes (it cannot know more without reading the
// pod), with no pod request.
func TestPodFailureFalselyRevertedDeleted(t *testing.T) {
	g := newRevertRig(t)
	falselyReverted(t, g)
	g.delete()
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("the PodFault is still there")
	}
	g.wantRestored()

	g = newRevertRig(t)
	falselyReverted(t, g)
	g.exclude()
	g.delete()
	g.podCalls = 0
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("a PodFault recorded Reverted is held while out of scope")
	}
	if g.podCalls != 0 {
		t.Errorf("%d pod requests out of scope, want none", g.podCalls)
	}
}

// The PodFault's own namespace being deleted takes the pod: the revert, refused by the scope or not, has nothing
// left to do and does not hold the PodFault (nor so the namespace's deletion).
func TestPodFailureNamespaceGoing(t *testing.T) {
	ctx := context.Background()
	g := newRevertRig(t)
	pf := g.applied()
	g.exclude()
	g.expire(pf)
	ns := &corev1.Namespace{}
	if err := g.raw.Get(ctx, types.NamespacedName{Name: "tac-x"}, ns); err != nil {
		t.Fatal(err)
	}
	ns.Finalizers = []string{"kubernetes"}
	if err := g.raw.Update(ctx, ns); err != nil {
		t.Fatal(err)
	}
	if err := g.raw.Delete(ctx, ns); err != nil {
		t.Fatal(err)
	}
	g.podCalls = 0
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonTargetGone)
	g.delete()
	g.mustReconcile()
	if g.podFault() != nil {
		t.Fatal("the PodFault holds its namespace's deletion")
	}
	if g.podCalls != 0 {
		t.Errorf("%d pod requests out of scope, want none", g.podCalls)
	}
}

// A PodFault rightly recorded Reverted whose pod no longer carries its label is left alone by the recheck: its
// recorded images are not put back over the pod's own, newer ones.
func TestPodFailureRevertedRecheckLeavesUnlabelledPod(t *testing.T) {
	ctx := context.Background()
	g := newRevertRig(t)
	pf := g.applied()
	g.expire(pf)
	g.mustReconcile()
	g.wantReverted(metav1.ConditionTrue, ReasonExpired)
	g.wantRestored()
	p := g.getPod()
	p.Spec.Containers[0].Image = "example.com/app:2"
	if err := g.raw.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	g.mustReconcile()
	g.delete()
	g.mustReconcile()
	if img := g.getPod().Spec.Containers[0].Image; img != "example.com/app:2" {
		t.Fatalf("the recheck put back %s over the pod's own example.com/app:2", img)
	}
}
