package controller

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/drp-safe/informer-operator/internal/resources"
)

// CacheOptions : le cache ne garde que ce dont l'opérateur a besoin — ses
// propres objets, les Secrets de son namespace (jetons) et l'EndpointSlice de
// l'API server —, pas tous les Secrets et ConfigMaps du cluster.
func CacheOptions(operatorNS string) cache.Options {
	managed := labels.SelectorFromSet(labels.Set{resources.ManagedByLabel: resources.ManagedByValue})
	onlyManaged := cache.ByObject{Label: managed}
	return cache.Options{ByObject: map[client.Object]cache.ByObject{
		&corev1.Secret{}: {Namespaces: map[string]cache.Config{
			operatorNS:          {},
			cache.AllNamespaces: {LabelSelector: managed},
		}},
		&corev1.ConfigMap{}:           onlyManaged,
		&corev1.ServiceAccount{}:      onlyManaged,
		&rbacv1.Role{}:                onlyManaged,
		&rbacv1.RoleBinding{}:         onlyManaged,
		&networkingv1.NetworkPolicy{}: onlyManaged,
		&batchv1.CronJob{}:            onlyManaged,
		&batchv1.Job{}:                onlyManaged,
		&discoveryv1.EndpointSlice{}: {Namespaces: map[string]cache.Config{
			"default": {LabelSelector: labels.SelectorFromSet(labels.Set{APIServerSliceLabel: "kubernetes"})},
		}},
	}}
}

// Setup enregistre les deux contrôleurs.
func Setup(mgr ctrl.Manager, operatorNS string) error {
	if err := (&InformerReconciler{
		Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: mgr.GetScheme(), OperatorNamespace: operatorNS,
	}).SetupWithManager(mgr); err != nil {
		return err
	}
	return (&InformerConfigReconciler{Client: mgr.GetClient(), OperatorNamespace: operatorNS}).SetupWithManager(mgr)
}
