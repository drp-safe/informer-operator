package controller

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
	"github.com/drp-safe/informer-operator/internal/resources"
)

// APIServerSliceLabel désigne les EndpointSlice du service default/kubernetes.
const APIServerSliceLabel = "kubernetes.io/service-name"

type tokenError struct{ msg string }

func (e tokenError) Error() string { return e.msg }

// readToken lit le jeton de la configuration dans le namespace de l'opérateur.
func readToken(ctx context.Context, c client.Reader, ns string, cfg *v1alpha1.InformerConfig) ([]byte, error) {
	ref := cfg.Spec.TokenSecretRef
	key := ref.Key
	if key == "" {
		key = "REPORT_TOKEN"
	}
	s := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, tokenError{fmt.Sprintf("Secret %s/%s introuvable", ns, ref.Name)}
		}
		return nil, err
	}
	v := s.Data[key]
	if len(v) == 0 {
		return nil, tokenError{fmt.Sprintf("clé %q absente ou vide dans le Secret %s/%s", key, ns, ref.Name)}
	}
	return v, nil
}

// apiServerEndpoints relève les adresses prêtes de l'API server, triées.
func apiServerEndpoints(ctx context.Context, c client.Reader) ([]resources.Endpoint, error) {
	var slices discoveryv1.EndpointSliceList
	if err := c.List(ctx, &slices, client.InNamespace("default"), client.MatchingLabels{APIServerSliceLabel: "kubernetes"}); err != nil {
		return nil, err
	}
	return endpointsFromSlices(slices.Items), nil
}

func endpointsFromSlices(slices []discoveryv1.EndpointSlice) []resources.Endpoint {
	seen := map[resources.Endpoint]bool{}
	var out []resources.Endpoint
	for _, s := range slices {
		var ports []int32
		for _, p := range s.Ports {
			if p.Port != nil && (p.Protocol == nil || *p.Protocol == corev1.ProtocolTCP) {
				ports = append(ports, *p.Port)
			}
		}
		for _, ep := range s.Endpoints {
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
				continue
			}
			for _, a := range ep.Addresses {
				addr, err := netip.ParseAddr(a)
				if err != nil {
					continue
				}
				for _, p := range ports {
					e := resources.Endpoint{Addr: addr, Port: p}
					if !seen[e] {
						seen[e] = true
						out = append(out, e)
					}
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if c := out[i].Addr.Compare(out[j].Addr); c != 0 {
			return c < 0
		}
		return out[i].Port < out[j].Port
	})
	return out
}

// InformerConfigReconciler tient à jour le statut d'une InformerConfig.
type InformerConfigReconciler struct {
	client.Client
	OperatorNamespace string
}

func (r *InformerConfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cfg := &v1alpha1.InformerConfig{}
	if err := r.Get(ctx, req.NamespacedName, cfg); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	var infs v1alpha1.InformerList
	if err := r.List(ctx, &infs, client.MatchingFields{configRefIndex: cfg.Name}); err != nil {
		return ctrl.Result{}, err
	}
	endpoints, err := apiServerEndpoints(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}

	patch := client.MergeFrom(cfg.DeepCopy())
	cfg.Status.Informers = int32(len(infs.Items))
	cfg.Status.APIServerEndpoints = nil
	for _, e := range endpoints {
		cfg.Status.APIServerEndpoints = append(cfg.Status.APIServerEndpoints, e.String())
	}
	cond := metav1.Condition{Type: ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: cfg.Generation,
		Message: "jeton et adresses de l'API server disponibles"}
	if _, err := readToken(ctx, r.Client, r.OperatorNamespace, cfg); err != nil {
		var te tokenError
		if !errors.As(err, &te) {
			return ctrl.Result{}, err
		}
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, ReasonTokenNotFound, err.Error()
	} else if len(endpoints) == 0 {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, ReasonAPIServerUnknown,
			"aucune adresse prête dans l'EndpointSlice default/kubernetes"
	}
	meta.SetStatusCondition(&cfg.Status.Conditions, cond)
	return ctrl.Result{}, r.Status().Patch(ctx, cfg, patch)
}

func (r *InformerConfigReconciler) SetupWithManager(mgr ctrl.Manager) error {
	all := func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list v1alpha1.InformerConfigList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		reqs := make([]reconcile.Request, 0, len(list.Items))
		for _, c := range list.Items {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name}})
		}
		return reqs
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("informerconfig").
		For(&v1alpha1.InformerConfig{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// Nombre d'Informer : création, suppression, ou changement de
		// configuration (l'ancienne et la nouvelle sont à recompter : toutes).
		Watches(&v1alpha1.Informer{}, handler.EnqueueRequestsFromMapFunc(all),
			builder.WithPredicates(predicate.Funcs{
				UpdateFunc: func(e event.UpdateEvent) bool {
					return configRefOf(e.ObjectOld.(*v1alpha1.Informer)) != configRefOf(e.ObjectNew.(*v1alpha1.Informer))
				},
			})).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, o client.Object) []reconcile.Request {
				if o.GetNamespace() != r.OperatorNamespace {
					return nil
				}
				return all(ctx, o)
			})).
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(all)).
		Complete(r)
}
