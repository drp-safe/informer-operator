// Commande manager : l'opérateur informer-operator.
package main

import (
	"flag"
	"net/http"
	"os"
	"time"
	// Base des fuseaux horaires embarquée : timeZone est validé dans
	// l'opérateur, et l'image n'a pas de /usr/share/zoneinfo.
	_ "time/tzdata"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
	"github.com/drp-safe/informer-operator/internal/controller"
)

// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete,namespace=informer-operator
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch,namespace=informer-operator

func main() {
	var metricsAddr, probeAddr string
	var leaderElect bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "Adresse des métriques Prometheus (ex. :8080) ; 0 les désactive.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Adresse des sondes de vie et de disponibilité.")
	flag.BoolVar(&leaderElect, "leader-elect", true, "Élection d'un meneur : une seule instance réconcilie à la fois.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")

	operatorNS := os.Getenv("POD_NAMESPACE")
	if operatorNS == "" {
		setupLog.Info("POD_NAMESPACE absent : informer-operator retenu")
		operatorNS = "informer-operator"
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "informer-operator.drp-safe.com",
		LeaderElectionNamespace: operatorNS,
		Cache:                   controller.CacheOptions(operatorNS),
	})
	if err != nil {
		setupLog.Error(err, "création du manager")
		os.Exit(1)
	}

	if err := controller.Setup(mgr, operatorNS); err != nil {
		setupLog.Error(err, "enregistrement des contrôleurs")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		os.Exit(1)
	}
	// Disponible seulement si l'API server répond : une NetworkPolicy dont les
	// adresses d'API server sont fausses (overlay non patché, nœud du plan de
	// contrôle remplacé) laisserait sinon un pod « Ready » qui ne fait rien.
	// Pas en liveness : un redémarrage n'y changerait rien.
	if err := mgr.AddReadyzCheck("apiserver", apiServerCheck(mgr.GetConfig())); err != nil {
		os.Exit(1)
	}

	setupLog.Info("démarrage", "namespace", operatorNS)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "arrêt du manager")
		os.Exit(1)
	}
}

// apiServerCheck interroge /version de l'API server, avec un délai court.
func apiServerCheck(cfg *rest.Config) healthz.Checker {
	c := rest.CopyConfig(cfg)
	c.Timeout = 3 * time.Second
	dc, err := discovery.NewDiscoveryClientForConfig(c)
	return func(*http.Request) error {
		if err != nil {
			return err
		}
		_, err := dc.ServerVersion()
		return err
	}
}
