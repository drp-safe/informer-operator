// Package controller contient les boucles de réconciliation des ressources
// Informer et InformerConfig.
package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
	"github.com/drp-safe/informer-operator/internal/resources"
)

const (
	FieldOwner = "informer-operator"

	// configRefIndex indexe les Informer par InformerConfig référencée.
	configRefIndex = "spec.configRef"

	ConditionReady = "Ready"
	// ConditionLastRun : issue du dernier Job. Ready ne dit que « déployé » ;
	// un envoi refusé ou bloqué par le réseau ne se voit qu'ici.
	ConditionLastRun = "LastRun"

	ReasonDeployed         = "Deployed"
	ReasonConfigNotFound   = "ConfigNotFound"
	ReasonTokenNotFound    = "TokenNotFound"
	ReasonInvalidSpec      = "InvalidSpec"
	ReasonConflict         = "Conflict"
	ReasonAPIServerUnknown = "APIServerUnknown"
	ReasonApplyFailed      = "ApplyFailed"
)

// +kubebuilder:rbac:groups=informer.drp-safe.com,resources=informers;informerconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=informer.drp-safe.com,resources=informers/status;informerconfigs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps;secrets;serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete
// Kubernetes n'accorde un droit dans un Role qu'à qui le détient déjà :
// l'opérateur doit pouvoir lister les pods pour créer le Role d'informer.
// +kubebuilder:rbac:groups="",resources=pods,verbs=list
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch

// InformerReconciler déploie les objets d'un Informer.
type InformerReconciler struct {
	client.Client
	// APIReader lit sans cache : le cache ne voit que les objets marqués par
	// l'opérateur, il ne révélerait pas un objet homonyme à ne pas écraser.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	// OperatorNamespace : où se trouvent les Secrets de jeton.
	OperatorNamespace string
}

func (r *InformerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	inf := &v1alpha1.Informer{}
	if err := r.Get(ctx, req.NamespacedName, inf); err != nil {
		// Supprimé : le ramasse-miettes retire les objets qui lui appartiennent.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	cfg := &v1alpha1.InformerConfig{}
	if err := r.Get(ctx, types.NamespacedName{Name: configRefOf(inf)}, cfg); err != nil {
		if apierrors.IsNotFound(err) {
			return r.fail(ctx, inf, ReasonConfigNotFound, fmt.Sprintf("InformerConfig %q introuvable", configRefOf(inf)), nil)
		}
		return ctrl.Result{}, err
	}

	token, err := readToken(ctx, r.Client, r.OperatorNamespace, cfg)
	if err != nil {
		var nf tokenError
		if errors.As(err, &nf) {
			return r.fail(ctx, inf, ReasonTokenNotFound, err.Error(), nil)
		}
		return ctrl.Result{}, err
	}

	endpoints, err := apiServerEndpoints(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	desired, err := resources.Build(resources.Input{Informer: inf, Config: cfg, Token: token, APIServer: endpoints})
	if err != nil {
		var invalid resources.InvalidSpecError
		if errors.As(err, &invalid) {
			return r.fail(ctx, inf, ReasonInvalidSpec, err.Error(), nil)
		}
		// Adresses de l'API server introuvables : réessayer plus tard.
		return r.fail(ctx, inf, ReasonAPIServerUnknown, err.Error(), &ctrl.Result{RequeueAfter: time.Minute})
	}

	if err := r.checkOwnership(ctx, inf); err != nil {
		var conflict ownershipError
		if errors.As(err, &conflict) {
			return r.fail(ctx, inf, ReasonConflict, err.Error(), nil)
		}
		return ctrl.Result{}, err
	}

	for _, obj := range []runtime.ApplyConfiguration{
		desired.ServiceAccount, desired.Role, desired.RoleBinding,
		desired.Secret, desired.ConfigMap, desired.NetworkPolicy, desired.CronJob,
	} {
		if err := r.Apply(ctx, obj, client.FieldOwner(FieldOwner), client.ForceOwnership); err != nil {
			logger.Error(err, "application impossible")
			return r.fail(ctx, inf, ReasonApplyFailed, err.Error(), &ctrl.Result{RequeueAfter: 30 * time.Second})
		}
	}

	cj := &batchv1.CronJob{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: inf.Namespace, Name: resources.CronJobName(inf.Name)}, cj); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}

	patch := client.MergeFrom(inf.DeepCopy())
	inf.Status.ObservedGeneration = inf.Generation
	inf.Status.Version = desired.Version
	inf.Status.ReportURL = desired.ReportURL
	inf.Status.Schedule = desired.Schedule
	inf.Status.LastScheduleTime = cj.Status.LastScheduleTime
	inf.Status.LastSuccessfulTime = cj.Status.LastSuccessfulTime
	meta.SetStatusCondition(&inf.Status.Conditions, metav1.Condition{
		Type: ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonDeployed,
		Message: fmt.Sprintf("informer %s déployé", desired.Version), ObservedGeneration: inf.Generation,
	})
	lastRun, err := r.lastRunCondition(ctx, inf)
	if err != nil {
		return ctrl.Result{}, err
	}
	if lastRun != nil {
		meta.SetStatusCondition(&inf.Status.Conditions, *lastRun)
	}
	return ctrl.Result{}, r.Status().Patch(ctx, inf, patch)
}

// fail note la cause dans le statut. result nil : rien à réessayer, une
// modification de l'Informer, de sa configuration ou du jeton relancera.
func (r *InformerReconciler) fail(ctx context.Context, inf *v1alpha1.Informer, reason, msg string, result *ctrl.Result) (ctrl.Result, error) {
	patch := client.MergeFrom(inf.DeepCopy())
	inf.Status.ObservedGeneration = inf.Generation
	meta.SetStatusCondition(&inf.Status.Conditions, metav1.Condition{
		Type: ConditionReady, Status: metav1.ConditionFalse, Reason: reason, Message: msg, ObservedGeneration: inf.Generation,
	})
	if err := r.Status().Patch(ctx, inf, patch); err != nil {
		return ctrl.Result{}, err
	}
	if result != nil {
		return *result, nil
	}
	return ctrl.Result{}, nil
}

type ownershipError struct{ msg string }

func (e ownershipError) Error() string { return e.msg }

// checkOwnership refuse d'écraser un objet homonyme qui n'appartient pas à
// cet Informer (ex. un CronJob déployé par kustomize avant la migration).
func (r *InformerReconciler) checkOwnership(ctx context.Context, inf *v1alpha1.Informer) error {
	ns, name := inf.Namespace, inf.Name
	for _, o := range []struct {
		obj  client.Object
		kind string
		name string
	}{
		{&corev1.ServiceAccount{}, "ServiceAccount", resources.ServiceAccountName(name)},
		{&rbacv1.Role{}, "Role", resources.RoleName(name)},
		{&rbacv1.RoleBinding{}, "RoleBinding", resources.RoleName(name)},
		{&corev1.Secret{}, "Secret", resources.SecretName(name)},
		{&corev1.ConfigMap{}, "ConfigMap", resources.ConfigMapName(name)},
		{&networkingv1.NetworkPolicy{}, "NetworkPolicy", resources.NetworkPolicyName(name)},
		{&batchv1.CronJob{}, "CronJob", resources.CronJobName(name)},
	} {
		err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: ns, Name: o.name}, o.obj)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if ref := metav1.GetControllerOf(o.obj); ref == nil || ref.UID != inf.UID {
			return ownershipError{fmt.Sprintf("%s %s/%s existe déjà et n'appartient pas à cet Informer ; le supprimer ou choisir un autre nom d'Informer", o.kind, ns, o.name)}
		}
	}
	return nil
}

func configRefOf(inf *v1alpha1.Informer) string {
	if inf.Spec.ConfigRef == "" {
		return "default"
	}
	return inf.Spec.ConfigRef
}

// SetupWithManager déclare les sources de réconciliation.
func (r *InformerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.Informer{}, configRefIndex,
		func(o client.Object) []string { return []string{configRefOf(o.(*v1alpha1.Informer))} }); err != nil {
		return err
	}

	// Tous les Informer d'une configuration.
	byConfig := func(ctx context.Context, cfgName string) []reconcile.Request {
		var list v1alpha1.InformerList
		if err := r.List(ctx, &list, client.MatchingFields{configRefIndex: cfgName}); err != nil {
			return nil
		}
		return requestsFor(list.Items)
	}

	return ctrl.NewControllerManagedBy(mgr).
		Named("informer").
		For(&v1alpha1.Informer{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Objets possédés : réparer une dérive, suivre les exécutions du CronJob.
		Owns(&batchv1.CronJob{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		// Issue des exécutions : les Jobs portent les labels du jobTemplate.
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, o client.Object) []reconcile.Request {
				name := o.GetLabels()[resources.InstanceLabel]
				if name == "" {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: name}}}
			})).
		// Version, URL de base, réseau… : tous les Informer de la configuration.
		Watches(&v1alpha1.InformerConfig{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, o client.Object) []reconcile.Request { return byConfig(ctx, o.GetName()) }),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Rotation du jeton : les Informer des configurations qui le lisent.
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, o client.Object) []reconcile.Request {
				if o.GetNamespace() != r.OperatorNamespace {
					return nil
				}
				var cfgs v1alpha1.InformerConfigList
				if err := r.List(ctx, &cfgs); err != nil {
					return nil
				}
				var reqs []reconcile.Request
				for _, c := range cfgs.Items {
					if c.Spec.TokenSecretRef.Name == o.GetName() {
						reqs = append(reqs, byConfig(ctx, c.Name)...)
					}
				}
				return reqs
			})).
		// Nœuds du plan de contrôle changés : toutes les NetworkPolicy.
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, _ client.Object) []reconcile.Request {
				var list v1alpha1.InformerList
				if err := r.List(ctx, &list); err != nil {
					return nil
				}
				return requestsFor(list.Items)
			})).
		Complete(r)
}

func requestsFor(items []v1alpha1.Informer) []reconcile.Request {
	reqs := make([]reconcile.Request, 0, len(items))
	for _, i := range items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: i.Namespace, Name: i.Name}})
	}
	return reqs
}

// lastRunCondition décrit le Job le plus récent de l'Informer ; nil tant
// qu'aucun n'a tourné.
func (r *InformerReconciler) lastRunCondition(ctx context.Context, inf *v1alpha1.Informer) (*metav1.Condition, error) {
	var jobs batchv1.JobList
	if err := r.List(ctx, &jobs, client.InNamespace(inf.Namespace),
		client.MatchingLabels{resources.InstanceLabel: inf.Name, resources.ManagedByLabel: resources.ManagedByValue}); err != nil {
		return nil, err
	}
	return lastRunFromJobs(jobs.Items, inf.Generation), nil
}

func lastRunFromJobs(jobs []batchv1.Job, generation int64) *metav1.Condition {
	var last *batchv1.Job
	for i := range jobs {
		if last == nil || jobs[i].CreationTimestamp.After(last.CreationTimestamp.Time) {
			last = &jobs[i]
		}
	}
	if last == nil {
		return nil
	}
	c := &metav1.Condition{Type: ConditionLastRun, Status: metav1.ConditionUnknown, Reason: "Running",
		Message: fmt.Sprintf("Job %s en cours", last.Name), ObservedGeneration: generation}
	for _, jc := range last.Status.Conditions {
		if jc.Status != corev1.ConditionTrue {
			continue
		}
		switch jc.Type {
		case batchv1.JobComplete:
			c.Status, c.Reason, c.Message = metav1.ConditionTrue, "Succeeded", fmt.Sprintf("Job %s réussi", last.Name)
		case batchv1.JobFailed:
			c.Status, c.Reason = metav1.ConditionFalse, "Failed"
			c.Message = fmt.Sprintf("Job %s en échec (%s) : voir kubectl logs -n %s job/%s", last.Name, jc.Reason, last.Namespace, last.Name)
		}
	}
	return c
}
