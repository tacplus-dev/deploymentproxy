package controller

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	deploymentproxyv1 "github.com/tacplus-dev/deploymentproxy/api/v1"
	"github.com/tacplus-dev/deploymentproxy/internal/config"
)

const (
	// PodFaultLabel marks a pod a PodFault of action Failure holds, with the PodFault's UID, so that no other
	// fault takes it meanwhile. deploymentproxy never trusts it otherwise: what it reverts, and how, is in the
	// PodFault's status.
	PodFaultLabel = "deploymentproxy.tacplus.dev/pod-fault"
	// PodFaultAnnotation names the PodFault (<namespace>/<name>) holding the pod, for people.
	PodFaultAnnotation = "deploymentproxy.tacplus.dev/pod-fault"
	// RevertFinalizer holds a PodFault of action Failure until its pod is put back.
	RevertFinalizer = "deploymentproxy.tacplus.dev/revert"
	// ServiceLabel names a pod's service; the exclusion list names services by it.
	ServiceLabel = "app.kubernetes.io/name"

	AppliedCondition  = "Applied"
	RevertedCondition = "Reverted"

	ReasonApplied             = "Applied"
	ReasonApplying            = "Applying"
	ReasonActive              = "Active"
	ReasonExpired             = "Expired"
	ReasonTargetGone          = "TargetGone"
	ReasonOtherDeployment     = "OtherDeployment"
	ReasonUnlabelledNamespace = "UnlabelledNamespace"
	ReasonExcludedNamespace   = "ExcludedNamespace"
	ReasonExcludedPod         = "ExcludedPod"
	ReasonSecretMaterial      = "SecretMaterial"
	ReasonTargetNotFound      = "TargetNotFound"
	ReasonTargetBusy          = "TargetBusy"
	ReasonOutOfBounds         = "OutOfBounds"
	ReasonInvalidSpec         = "InvalidSpec"
	ReasonNotApplied          = "NotApplied"

	// The hard bounds of a PodFault.
	MinFaultDuration      = time.Second
	MaxFaultDuration      = 5 * time.Minute
	MaxGracePeriodSeconds = 30

	// scopeRetry is how often a Failure's revert the scope refuses is tried again: neither the configuration nor
	// a namespace's labels trigger a reconcile.
	scopeRetry = 30 * time.Second
)

var (
	// excludedNamespaces are never targeted, beyond every kube-* one and those configured; a namespace outside
	// the requesting deployment is refused anyway, these hold even if one is mislabelled.
	excludedNamespaces = []string{"default", "deploymentproxy", "letsencrypt", "cert-manager"}
	// excludedServices are never targeted, beyond those configured: certificate issuance and the chaos
	// controller that asks.
	excludedServices = []string{"letsencrypt", "cert-manager", "chaos-controller"}
)

// PodFaultReconciler reconciles PodFault objects: it applies each fault once, if the requesting deployment may
// have it, and reverts it at its end or when the object is deleted.
type PodFaultReconciler struct {
	Client client.Client
	// APIReader reads PodFaults and pods uncached: a fault is applied once, so each reconcile must see the status
	// the last one wrote; and pods are not cached at all.
	APIReader client.Reader
	// Config returns the current configuration; it is called on every reconcile.
	Config func() (*config.Config, error)
	// Now is the clock; time.Now if nil.
	Now func() time.Time
}

// SetupWithManager registers the controller.
func (r *PodFaultReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("podfault").
		For(&deploymentproxyv1.PodFault{}).
		Complete(r)
}

func (r *PodFaultReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile applies a PodFault, reverts it at its end, or reverts it when it is deleted.
func (r *PodFaultReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	pf := &deploymentproxyv1.PodFault{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, pf); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if pf.DeletionTimestamp != nil {
		return r.finalize(ctx, pf)
	}

	before := pf.DeepCopy()
	pf.Status.Tag = pf.Spec.Tag
	applied := meta.FindStatusCondition(pf.Status.Conditions, AppliedCondition)
	var result reconcile.Result
	var err error
	switch {
	case applied == nil || applied.Status != metav1.ConditionTrue && (applied.Reason == ReasonError || applied.Reason == ReasonApplying):
		result, err = r.apply(ctx, before, pf)
		if err == nil && !meta.IsStatusConditionTrue(pf.Status.Conditions, AppliedCondition) && owesRevert(pf) {
			result, err = r.revert(ctx, pf, ReasonNotApplied, "the fault was not applied")
		}
	case applied.Status != metav1.ConditionTrue:
		// Refused: the spec is immutable, so it stays refused. A retry refused after the pod may have been
		// patched puts it back.
		if owesRevert(pf) {
			result, err = r.revert(ctx, pf, ReasonNotApplied, "the fault was not applied")
		}
	case meta.IsStatusConditionTrue(pf.Status.Conditions, RevertedCondition):
		if pf.Spec.Action == deploymentproxyv1.PodFailure && meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition).Reason == ReasonExpired {
			result, err = r.recheck(ctx, pf)
		}
	default:
		result, err = r.revertAtEnd(ctx, pf)
	}
	if serr := r.writeStatus(ctx, before, pf); serr != nil {
		return reconcile.Result{}, errors.Join(err, serr)
	}
	return result, err
}

// apply checks pf and applies it, or records why not. The pod is chosen, and recorded in status (with the images
// a Failure replaces), before anything is done to it; a retry acts on that pod only, so a fault never takes a
// second pod. before is kept equal to the status last written.
func (r *PodFaultReconciler) apply(ctx context.Context, before, pf *deploymentproxyv1.PodFault) (reconcile.Result, error) {
	err := r.applyOnce(ctx, before, pf)
	var refused *refusal
	switch {
	case errors.As(err, &refused):
		setCondition(pf, AppliedCondition, metav1.ConditionFalse, refused.reason, refused.message)
		return reconcile.Result{}, nil
	case err != nil:
		setCondition(pf, AppliedCondition, metav1.ConditionFalse, ReasonError, err.Error())
		return reconcile.Result{}, err
	}
	start := metav1.NewTime(r.now().Truncate(time.Second))
	end := metav1.NewTime(start.Add(mustDuration(pf.Spec.Duration)))
	pf.Status.StartTime, pf.Status.EndTime = &start, &end
	setCondition(pf, AppliedCondition, metav1.ConditionTrue, ReasonApplied, fmt.Sprintf("%s of pod %s/%s", pf.Spec.Action, pf.Status.Namespace, pf.Status.Pod))
	setCondition(pf, RevertedCondition, metav1.ConditionFalse, ReasonActive, "reverted at "+end.UTC().Format(time.RFC3339))
	log.FromContext(ctx).Info("applied pod fault", "action", pf.Spec.Action, "pod", pf.Status.Namespace+"/"+pf.Status.Pod, "tag", pf.Spec.Tag)
	return reconcile.Result{RequeueAfter: end.Sub(r.now())}, nil
}

func (r *PodFaultReconciler) applyOnce(ctx context.Context, before, pf *deploymentproxyv1.PodFault) error {
	cfg, err := r.Config()
	if err != nil {
		return err
	}
	chosen := pf.Status.PodUID == ""
	if chosen {
		pod, err := r.target(ctx, cfg, pf)
		if err != nil {
			return err
		}
		if pf.Spec.Action == deploymentproxyv1.PodFailure && !controllerutil.ContainsFinalizer(pf, RevertFinalizer) {
			base := pf.DeepCopy()
			controllerutil.AddFinalizer(pf, RevertFinalizer)
			if err := r.Client.Patch(ctx, pf, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
				return err
			}
			*before = *pf.DeepCopy()
			pf.Status.Tag = pf.Spec.Tag
		}
		pf.Status.Namespace, pf.Status.Pod, pf.Status.PodUID = pod.Namespace, pod.Name, pod.UID
		if pf.Spec.Action == deploymentproxyv1.PodFailure {
			pf.Status.OriginalImages = imagesOf(pod)
		}
		setCondition(pf, AppliedCondition, metav1.ConditionUnknown, ReasonApplying, fmt.Sprintf("%s of pod %s/%s", pf.Spec.Action, pod.Namespace, pod.Name))
		if err := r.writeStatus(ctx, before, pf); err != nil {
			return err
		}
		*before = *pf.DeepCopy()
	}

	if !chosen {
		if err := r.checkScope(ctx, cfg, pf, pf.Status.Namespace); err != nil {
			return err
		}
	}
	gone := &refusal{ReasonTargetNotFound, "pod " + pf.Status.Namespace + "/" + pf.Status.Pod + " went away before the fault was applied"}
	switch pf.Spec.Action {
	case deploymentproxyv1.PodKill:
		grace := int64(0)
		if pf.Spec.GracePeriodSeconds != nil {
			grace = *pf.Spec.GracePeriodSeconds
		}
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: pf.Status.Namespace, Name: pf.Status.Pod}}
		err := r.Client.Delete(ctx, p, client.Preconditions{UID: &pf.Status.PodUID}, client.GracePeriodSeconds(grace))
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			if chosen {
				return gone
			}
			return nil // the pod is gone: a retry after the delete itself succeeded
		}
		return err
	case deploymentproxyv1.PodFailure:
		p := &corev1.Pod{}
		err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: pf.Status.Namespace, Name: pf.Status.Pod}, p)
		if apierrors.IsNotFound(err) || err == nil && p.UID != pf.Status.PodUID {
			return gone
		}
		if err != nil {
			return err
		}
		if p.Labels[PodFaultLabel] == string(pf.UID) {
			return nil // applied before its status was written
		}
		if err := checkPod(cfg, pf, p); err != nil {
			return err
		}
		if images := imagesOf(p); !equality.Semantic.DeepEqual(images, pf.Status.OriginalImages) && !slices.Contains(slices.Collect(maps.Values(images)), cfg.Chaos.FailureImage) {
			// Changed since it was chosen: record what is put back before replacing it (never the failure
			// image itself, from a patch whose label was since removed).
			pf.Status.OriginalImages = images
		}
		if meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition) == nil {
			// Recorded before the patch (see putBack): from here on the pod may hold the failure image.
			setCondition(pf, RevertedCondition, metav1.ConditionFalse, ReasonApplying, "the pod may hold the failure image until it is put back")
		}
		if err := r.writeStatus(ctx, before, pf); err != nil {
			return err
		}
		*before = *pf.DeepCopy()
		base := p.DeepCopy()
		for i := range p.Spec.Containers {
			p.Spec.Containers[i].Image = cfg.Chaos.FailureImage
		}
		if p.Labels == nil {
			p.Labels = map[string]string{}
		}
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Labels[PodFaultLabel] = string(pf.UID)
		p.Annotations[PodFaultAnnotation] = client.ObjectKeyFromObject(pf).String()
		err = r.Client.Patch(ctx, p, client.StrategicMergeFrom(base, client.MergeFromWithOptimisticLock{}))
		if apierrors.IsNotFound(err) {
			return gone
		}
		return err
	}
	return fmt.Errorf("unknown action %q", pf.Spec.Action)
}

func imagesOf(p *corev1.Pod) map[string]string {
	images := map[string]string{}
	for _, c := range p.Spec.Containers {
		images[c.Name] = c.Image
	}
	return images
}

// mustDuration parses a duration checkSpec has accepted.
func mustDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		panic(err)
	}
	return d
}

// target checks pf's spec, its requester and its target, and returns the pod it is to act on.
func (r *PodFaultReconciler) target(ctx context.Context, cfg *config.Config, pf *deploymentproxyv1.PodFault) (*corev1.Pod, error) {
	if _, err := checkSpec(&pf.Spec); err != nil {
		return nil, err
	}
	namespace := pf.Spec.Target.Namespace
	if namespace == "" {
		namespace = pf.Namespace
	}
	if err := r.checkScope(ctx, cfg, pf, namespace); err != nil {
		return nil, err
	}
	return r.choosePod(ctx, cfg, pf, namespace)
}

// checkScope refuses namespace as a target of pf unless pf's own namespace is a deployment namespace and namespace
// is one of that deployment's. It is checked again before each action on the pod recorded in status.
func (r *PodFaultReconciler) checkScope(ctx context.Context, cfg *config.Config, pf *deploymentproxyv1.PodFault, namespace string) error {
	parent := &corev1.Namespace{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: pf.Namespace}, parent); err != nil {
		return err
	}
	deployment, err := deploymentOf(parent)
	if err != nil {
		return err
	}
	return r.checkNamespace(ctx, cfg, deployment, pf.Namespace, namespace)
}

// checkSpec checks pf's parameters against their bounds and returns its duration.
func checkSpec(spec *deploymentproxyv1.PodFaultSpec) (time.Duration, error) {
	d, err := time.ParseDuration(spec.Duration)
	if err != nil {
		return 0, &refusal{ReasonInvalidSpec, fmt.Sprintf("duration %q is not a duration (30s, 2m)", spec.Duration)}
	}
	if d < MinFaultDuration || d > MaxFaultDuration {
		return 0, &refusal{ReasonOutOfBounds, fmt.Sprintf("duration %s is not within %s to %s", d, MinFaultDuration, MaxFaultDuration)}
	}
	if g := spec.GracePeriodSeconds; g != nil {
		if spec.Action != deploymentproxyv1.PodKill {
			return 0, &refusal{ReasonInvalidSpec, "gracePeriodSeconds applies to Kill only"}
		}
		if *g < 0 || *g > MaxGracePeriodSeconds {
			return 0, &refusal{ReasonOutOfBounds, fmt.Sprintf("gracePeriodSeconds %d is not within 0 to %d", *g, MaxGracePeriodSeconds)}
		}
	}
	t := spec.Target
	if (t.Pod == "") == (t.Selector == nil) {
		return 0, &refusal{ReasonInvalidSpec, "target needs exactly one of pod and selector"}
	}
	if t.Selector != nil {
		if len(t.Selector.MatchLabels) == 0 && len(t.Selector.MatchExpressions) == 0 {
			return 0, &refusal{ReasonInvalidSpec, "target.selector is empty"}
		}
		if _, err := metav1.LabelSelectorAsSelector(t.Selector); err != nil {
			return 0, &refusal{ReasonInvalidSpec, "target.selector: " + err.Error()}
		}
	}
	return d, nil
}

// checkNamespace refuses a target namespace that is excluded or is not the requesting deployment's: its
// deployment namespace (where the request is) or one of the tenant namespaces deploymentproxy made for it.
func (r *PodFaultReconciler) checkNamespace(ctx context.Context, cfg *config.Config, deployment, requester, name string) error {
	if strings.HasPrefix(name, "kube-") || slices.Contains(excludedNamespaces, name) || slices.Contains(cfg.Chaos.ExcludedNamespaces, name) {
		return &refusal{ReasonExcludedNamespace, "namespace " + name + " is excluded"}
	}
	ns := &corev1.Namespace{}
	if err := r.Client.Get(ctx, types.NamespacedName{Name: name}, ns); apierrors.IsNotFound(err) {
		return &refusal{ReasonTargetNotFound, "namespace " + name + " does not exist"}
	} else if err != nil {
		return err
	}
	if name == requester {
		return nil
	}
	if owner, ok := ns.Labels[OwnerLabel]; ok {
		if req, _ := ownerOf(ns); owner == deployment && req.Namespace == requester {
			return nil
		}
		return &refusal{ReasonOtherDeployment, "namespace " + name + " is not a tenant namespace of deployment " + deployment}
	}
	if d, ok := ns.Labels[DeploymentLabel]; ok {
		return &refusal{ReasonOtherDeployment, fmt.Sprintf("namespace %s is deployment %q's, not the requesting namespace %s", name, d, requester)}
	}
	return &refusal{ReasonUnlabelledNamespace, "namespace " + name + " has neither " + DeploymentLabel + " nor " + OwnerLabel}
}

// choosePod returns the pod pf targets in namespace: the one named, or one of those its selector matches that it
// may target.
func (r *PodFaultReconciler) choosePod(ctx context.Context, cfg *config.Config, pf *deploymentproxyv1.PodFault, namespace string) (*corev1.Pod, error) {
	var pods []corev1.Pod
	if name := pf.Spec.Target.Pod; name != "" {
		p := corev1.Pod{}
		if err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &p); apierrors.IsNotFound(err) {
			return nil, &refusal{ReasonTargetNotFound, "pod " + namespace + "/" + name + " does not exist"}
		} else if err != nil {
			return nil, err
		}
		pods = append(pods, p)
	} else {
		sel, err := metav1.LabelSelectorAsSelector(pf.Spec.Target.Selector)
		if err != nil {
			return nil, &refusal{ReasonInvalidSpec, err.Error()}
		}
		var list corev1.PodList
		if err := r.APIReader.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabelsSelector{Selector: sel}); err != nil {
			return nil, err
		}
		pods = list.Items
		sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
	}

	var eligible []*corev1.Pod
	var first error
	for i := range pods {
		p := &pods[i]
		err := checkPod(cfg, pf, p)
		if err == nil {
			eligible = append(eligible, p)
		} else if first == nil {
			first = err
		}
	}
	switch {
	case len(eligible) > 0:
		return eligible[randomIndex(len(eligible))], nil
	case first != nil:
		return nil, first
	default:
		return nil, &refusal{ReasonTargetNotFound, "no pod in " + namespace + " matches target.selector"}
	}
}

// randomIndex returns an index in [0, n), n > 0, from crypto/rand. Which pod a fault picks is no secret, but
// math/rand fails the security scan (gosec G404, #20), and one draw per PodFault costs nothing.
func randomIndex(n int) int {
	i, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err) // crypto/rand.Reader never fails (Go 1.24+)
	}
	return int(i.Int64())
}

// checkPod refuses a pod that is going, excluded, holds secret material, or is held by another fault.
func checkPod(cfg *config.Config, pf *deploymentproxyv1.PodFault, p *corev1.Pod) error {
	where := p.Namespace + "/" + p.Name
	if p.DeletionTimestamp != nil {
		return &refusal{ReasonTargetNotFound, "pod " + where + " is being deleted"}
	}
	if s := p.Labels[ServiceLabel]; s != "" && (slices.Contains(excludedServices, s) || slices.Contains(cfg.Chaos.ExcludedServices, s)) {
		return &refusal{ReasonExcludedPod, "pod " + where + " is service " + s + ", which is excluded"}
	}
	for _, v := range p.Spec.Volumes {
		if mountsSecret(v) {
			return &refusal{ReasonSecretMaterial, "pod " + where + " mounts secret material (volume " + v.Name + ")"}
		}
	}
	if other, ok := p.Labels[PodFaultLabel]; ok && other != string(pf.UID) {
		return &refusal{ReasonTargetBusy, "pod " + where + " is held by PodFault " + p.Annotations[PodFaultAnnotation]}
	}
	return nil
}

// mountsSecret reports whether a volume carries a Secret or a CSI driver's content (secret stores mount by CSI).
func mountsSecret(v corev1.Volume) bool {
	if v.Secret != nil || v.CSI != nil {
		return true
	}
	if v.Projected != nil {
		for _, s := range v.Projected.Sources {
			if s.Secret != nil {
				return true
			}
		}
	}
	return false
}

// revertAtEnd reverts an applied fault once its end time has come.
func (r *PodFaultReconciler) revertAtEnd(ctx context.Context, pf *deploymentproxyv1.PodFault) (reconcile.Result, error) {
	if pf.Status.EndTime == nil {
		return reconcile.Result{}, fmt.Errorf("applied PodFault %s has no endTime", pf.Name)
	}
	if left := pf.Status.EndTime.Sub(r.now()); left > 0 {
		return reconcile.Result{RequeueAfter: left}, nil
	}
	return r.revert(ctx, pf, ReasonExpired, "the fault ended")
}

// revert puts back a Failure's pod and records Reverted True with reason and message. While the scope refuses the
// revert it records Reverted False with the refusal, and tries again: it never says Reverted with the pod unrestored.
func (r *PodFaultReconciler) revert(ctx context.Context, pf *deploymentproxyv1.PodFault, reason, message string) (reconcile.Result, error) {
	if pf.Spec.Action == deploymentproxyv1.PodFailure {
		put, err := r.putBack(ctx, pf, false)
		var refused *refusal
		switch {
		case errors.As(err, &refused):
			retain(ctx, pf, refused)
			return reconcile.Result{RequeueAfter: scopeRetry}, nil
		case err != nil:
			return reconcile.Result{}, err
		case put == putBackGone:
			reason, message = ReasonTargetGone, "pod "+pf.Status.Namespace+"/"+pf.Status.Pod+" is gone; nothing to put back"
		case put == putBackDone:
			message += "; the pod's images are put back"
		default:
			message += "; the pod does not hold this fault's failure image"
		}
	}
	setCondition(pf, RevertedCondition, metav1.ConditionTrue, reason, message)
	log.FromContext(ctx).Info("reverted pod fault", "action", pf.Spec.Action, "pod", pf.Status.Namespace+"/"+pf.Status.Pod, "reason", reason, "tag", pf.Spec.Tag)
	return reconcile.Result{}, nil
}

// retain records that the scope refuses a Failure's revert. It says only what the refusal says (of the namespaces
// and the configuration), nothing of the pod, which is not read out of scope.
func retain(ctx context.Context, pf *deploymentproxyv1.PodFault, refused *refusal) {
	setCondition(pf, RevertedCondition, metav1.ConditionFalse, refused.reason, "not put back: "+refused.message+"; tried again every "+scopeRetry.String())
	log.FromContext(ctx).Info("not reverting a pod out of scope", "pod", pf.Status.Namespace+"/"+pf.Status.Pod, "reason", refused.Error(), "tag", pf.Spec.Tag)
}

// recheck puts back a pod still holding this fault's failure image although its PodFault says Reverted at its end:
// before #64 a revert the scope refused was recorded as done. Only in scope, and only the recorded pod that still
// carries this fault's label; out of scope it reads nothing and records nothing.
func (r *PodFaultReconciler) recheck(ctx context.Context, pf *deploymentproxyv1.PodFault) (reconcile.Result, error) {
	put, err := r.putBack(ctx, pf, true)
	var refused *refusal
	if errors.As(err, &refused) {
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	if put == putBackDone {
		setCondition(pf, RevertedCondition, metav1.ConditionTrue, ReasonExpired, "the fault ended; the pod's images are put back (late: an earlier revert was refused by the scope)")
		log.FromContext(ctx).Info("reverted pod fault recorded reverted without it", "pod", pf.Status.Namespace+"/"+pf.Status.Pod, "tag", pf.Spec.Tag)
	}
	return reconcile.Result{}, nil
}

// owesRevert reports whether pf is a Failure whose pod may hold the failure image and is not put back yet.
func owesRevert(pf *deploymentproxyv1.PodFault) bool {
	c := meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition)
	return pf.Spec.Action == deploymentproxyv1.PodFailure && c != nil && c.Status != metav1.ConditionTrue
}

// finalize reverts a deleted PodFault's Failure, if it may still hold its pod, and lets the object go. While the
// scope refuses the revert it holds the object, records the refusal and tries again.
func (r *PodFaultReconciler) finalize(ctx context.Context, pf *deploymentproxyv1.PodFault) (reconcile.Result, error) {
	if !controllerutil.ContainsFinalizer(pf, RevertFinalizer) {
		return reconcile.Result{}, nil
	}
	var refused *refusal
	switch c := meta.FindStatusCondition(pf.Status.Conditions, RevertedCondition); {
	case c == nil:
		// Never patched (Reverted is recorded before the patch): nothing to put back, and neither the scope nor
		// the pod is read, so an out-of-scope fault that never acted does not hold its deletion.
	case c.Status != metav1.ConditionTrue:
		_, err := r.putBack(ctx, pf, false)
		if errors.As(err, &refused) {
			before := pf.DeepCopy()
			retain(ctx, pf, refused)
			return reconcile.Result{RequeueAfter: scopeRetry}, r.writeStatus(ctx, before, pf)
		}
		if err != nil {
			return reconcile.Result{}, err
		}
		log.FromContext(ctx).Info("reverted pod fault of a deleted PodFault", "pod", pf.Status.Namespace+"/"+pf.Status.Pod, "tag", pf.Spec.Tag)
	default:
		// Recorded reverted: put back only a pod that still carries this fault's label (recheck); out of scope
		// nothing more can be known, and the object goes.
		if _, err := r.putBack(ctx, pf, true); err != nil && !errors.As(err, &refused) {
			return reconcile.Result{}, err
		}
	}
	base := pf.DeepCopy()
	controllerutil.RemoveFinalizer(pf, RevertFinalizer)
	return reconcile.Result{}, r.Client.Patch(ctx, pf, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// putBackResult is what putBack did.
type putBackResult int

const (
	putBackNothing putBackResult = iota // the pod does not hold this fault's failure image
	putBackDone                         // the recorded images are put back on the recorded pod
	putBackGone                         // the recorded pod (or its namespace) is gone
)

// putBack restores the images a Failure replaced on the pod recorded in pf's status, and removes its label. It acts
// only on the pod with the recorded UID, with the recorded images, and leaves alone a pod another PodFault holds; it
// is idempotent. strict puts back only a pod that still carries this fault's label.
//
// What a Failure's status records, in the order it is written (#64):
//   - no podUID: no pod chosen; nothing to put back.
//   - podUID and originalImages, no Reverted condition: the pod is chosen and never patched. Deleting the PodFault
//     lets it go without reading the scope or the pod.
//   - Reverted False (Applying, written just before the patch; Active once Applied; or a scope refusal): the pod may
//     hold the failure image, and a revert is owed. The pod is read and written only behind the scope check; while
//     the scope refuses, putBack returns the refusal and the caller records it and tries again.
//   - Reverted True: put back (or the pod gone, or never patched).
//
// The PodFault's own namespace going, or the target namespace gone (in scope otherwise), means the pod is too:
// putBackGone. A tenant namespace going out of scope is refused like any other; its deletion holds no PodFault.
func (r *PodFaultReconciler) putBack(ctx context.Context, pf *deploymentproxyv1.PodFault, strict bool) (putBackResult, error) {
	if pf.Status.PodUID == "" {
		return putBackNothing, nil
	}
	cfg, err := r.Config()
	if err != nil {
		return putBackNothing, err
	}
	if pf.Status.Namespace == pf.Namespace {
		// The PodFault's own namespace going (it holds the deletion until the finalizer goes) takes the pod with
		// it: the requester knows that much already.
		// trace: unrelated: a reconcile acts for no inbound request; these reads and writes are the controller's own.
		ns := &corev1.Namespace{}
		if err := r.Client.Get(ctx, types.NamespacedName{Name: pf.Namespace}, ns); err != nil {
			return putBackNothing, err
		} else if ns.DeletionTimestamp != nil {
			return putBackGone, nil
		}
	}
	if err := r.checkScope(ctx, cfg, pf, pf.Status.Namespace); err != nil {
		var refused *refusal
		if errors.As(err, &refused) && refused.reason == ReasonTargetNotFound {
			return putBackGone, nil // the namespace does not exist, nor its pods
		}
		return putBackNothing, err // a refusal included: no pod is read or written out of scope
	}
	p := &corev1.Pod{}
	err = r.APIReader.Get(ctx, types.NamespacedName{Namespace: pf.Status.Namespace, Name: pf.Status.Pod}, p)
	if apierrors.IsNotFound(err) || err == nil && p.UID != pf.Status.PodUID {
		return putBackGone, nil
	}
	if err != nil {
		return putBackNothing, err
	}
	held := p.Labels[PodFaultLabel]
	if held != string(pf.UID) && (strict || held != "" || !meta.IsStatusConditionTrue(pf.Status.Conditions, AppliedCondition)) {
		return putBackNothing, nil // never applied here, or the pod is another fault's now
	}
	base := p.DeepCopy()
	for i := range p.Spec.Containers {
		if img, ok := pf.Status.OriginalImages[p.Spec.Containers[i].Name]; ok {
			p.Spec.Containers[i].Image = img
		}
	}
	delete(p.Labels, PodFaultLabel)
	delete(p.Annotations, PodFaultAnnotation)
	err = r.Client.Patch(ctx, p, client.StrategicMergeFrom(base, client.MergeFromWithOptimisticLock{}))
	if apierrors.IsNotFound(err) {
		return putBackGone, nil
	}
	if err != nil {
		return putBackNothing, err
	}
	return putBackDone, nil
}

func setCondition(pf *deploymentproxyv1.PodFault, typ string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&pf.Status.Conditions, metav1.Condition{
		Type:               typ,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: pf.Generation,
	})
}

// writeStatus records pf's status, if it changed.
func (r *PodFaultReconciler) writeStatus(ctx context.Context, before, pf *deploymentproxyv1.PodFault) error {
	if equality.Semantic.DeepEqual(before.Status, pf.Status) {
		return nil
	}
	return r.Client.Status().Patch(ctx, pf, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}
