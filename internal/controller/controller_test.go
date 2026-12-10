package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
	"github.com/drp-safe/informer-operator/internal/resources"
)

const operatorNS = "informer-operator"

var k8s client.Client

// TestMain démarre un vrai serveur d'API (envtest) et l'opérateur, configuré
// comme en production (cache filtré compris). Sans les binaires d'envtest
// (KUBEBUILDER_ASSETS, voir le Makefile), les tests sont ignorés.
func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		fmt.Println("KUBEBUILDER_ASSETS absent : tests du contrôleur ignorés (make test)")
		os.Exit(0)
	}
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd")}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		panic(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"},
		Cache: CacheOptions(operatorNS),
	})
	if err != nil {
		panic(err)
	}
	if err := Setup(mgr, operatorNS); err != nil {
		panic(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := mgr.Start(ctx); err != nil {
			panic(err)
		}
	}()
	// Client direct, sans cache : le test voit tout ce qui existe.
	if k8s, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		panic(err)
	}

	code := m.Run()
	cancel()
	_ = env.Stop()
	os.Exit(code)
}

// eventually réessaie cond jusqu'à ce qu'elle ne renvoie plus d'erreur.
func eventually(t *testing.T, what string, cond func() error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if err = cond(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s : %v", what, err)
}

func create(t *testing.T, obj client.Object) {
	t.Helper()
	if err := k8s.Create(context.Background(), obj); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func namespace(t *testing.T, name string) {
	create(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
}

func get(obj client.Object, ns, name string) error {
	return k8s.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, obj)
}

// ready attend la condition Ready de l'Informer avec la raison donnée.
func ready(t *testing.T, ns, name string, status metav1.ConditionStatus, reason string) *v1alpha1.Informer {
	t.Helper()
	inf := &v1alpha1.Informer{}
	eventually(t, fmt.Sprintf("%s/%s Ready=%s (%s)", ns, name, status, reason), func() error {
		if err := get(inf, ns, name); err != nil {
			return err
		}
		c := meta.FindStatusCondition(inf.Status.Conditions, ConditionReady)
		if c == nil || c.Status != status || c.Reason != reason || inf.Status.ObservedGeneration != inf.Generation {
			return fmt.Errorf("condition %+v", c)
		}
		return nil
	})
	return inf
}

func cronImage(t *testing.T, ns, name string) string {
	t.Helper()
	cj := &batchv1.CronJob{}
	if err := get(cj, ns, name); err != nil {
		t.Fatal(err)
	}
	return cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image
}

func setupConfig(t *testing.T, name, secret string) {
	t.Helper()
	namespace(t, operatorNS)
	create(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secret, Namespace: operatorNS},
		Data:       map[string][]byte{"REPORT_TOKEN": []byte("jeton-1")},
	})
	create(t, &v1alpha1.InformerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.InformerConfigSpec{
			Image: "ghcr.io/drp-safe/informer", Version: "1.1.0",
			ReportBaseURL: "http://pra-backend.pra.svc.cluster.local:8080", AllowInsecure: true,
			ReportPath:     "/api/webhooks/image-inventory",
			TokenSecretRef: v1alpha1.SecretKeyRef{Name: secret, Key: "REPORT_TOKEN"},
			Schedule:       "15 4 * * *", TimeZone: "Europe/Paris",
			PodLabels: map[string]string{"env": "production"},
			Destination: v1alpha1.Destination{InCluster: &v1alpha1.InClusterDestination{
				Namespace: "pra", PodSelector: map[string]string{"app": "pra-backend"}, Port: 8080,
			}},
		},
	})
}

func informer(ns, name, cfg string) *v1alpha1.Informer {
	return &v1alpha1.Informer{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       v1alpha1.InformerSpec{ConfigRef: cfg, ReportParams: map[string]string{"system_id": ns}},
	}
}

func TestDeployUpgradeAndRotate(t *testing.T) {
	ctx := context.Background()
	setupConfig(t, "default", "informer-token")
	namespace(t, "longhorn-system")
	create(t, informer("longhorn-system", "informer", ""))

	inf := ready(t, "longhorn-system", "informer", metav1.ConditionTrue, ReasonDeployed)
	if inf.Status.Version != "1.1.0" ||
		inf.Status.ReportURL != "http://pra-backend.pra.svc.cluster.local:8080/api/webhooks/image-inventory?system_id=longhorn-system" {
		t.Errorf("statut : %+v", inf.Status)
	}

	// Les 7 objets, chacun possédé par l'Informer (suppression en cascade).
	for _, o := range []struct {
		obj  client.Object
		name string
	}{
		{&corev1.ServiceAccount{}, "informer"},
		{&rbacv1.Role{}, "informer-pod-lister"},
		{&rbacv1.RoleBinding{}, "informer-pod-lister"},
		{&corev1.Secret{}, "informer-token"},
		{&corev1.ConfigMap{}, "informer-settings"},
		{&networkingv1.NetworkPolicy{}, "informer"},
		{&batchv1.CronJob{}, "informer"},
	} {
		if err := get(o.obj, "longhorn-system", o.name); err != nil {
			t.Fatalf("%T %s : %v", o.obj, o.name, err)
		}
		if ref := metav1.GetControllerOf(o.obj); ref == nil || ref.UID != inf.UID {
			t.Errorf("%T %s : propriétaire %v", o.obj, o.name, ref)
		}
	}
	if img := cronImage(t, "longhorn-system", "informer"); img != "ghcr.io/drp-safe/informer:1.1.0" {
		t.Errorf("image %s", img)
	}
	np := &networkingv1.NetworkPolicy{}
	_ = get(np, "longhorn-system", "informer")
	if len(np.Spec.Egress) != 3 || len(np.Spec.Egress[1].To) == 0 || np.Spec.Egress[1].To[0].IPBlock == nil {
		t.Errorf("NetworkPolicy : règle API server absente : %+v", np.Spec.Egress)
	}

	// Montée de version pour tous : un seul changement sur la configuration.
	cfg := &v1alpha1.InformerConfig{}
	_ = get(cfg, "", "default")
	cfg.Spec.Version = "1.2.0"
	cfg.Spec.ReportBaseURL = "http://autre-backend.pra.svc.cluster.local:8080"
	cfg.Spec.ReportPath = "/api/v2/inventory"
	if err := k8s.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "version et URL propagées", func() error {
		if img := cronImage(t, "longhorn-system", "informer"); img != "ghcr.io/drp-safe/informer:1.2.0" {
			return fmt.Errorf("image %s", img)
		}
		cm := &corev1.ConfigMap{}
		_ = get(cm, "longhorn-system", "informer-settings")
		if !strings.Contains(cm.Data["config.yaml"], "base_url: http://autre-backend") ||
			!strings.Contains(cm.Data["config.yaml"], "path: /api/v2/inventory?system_id=longhorn-system") {
			return fmt.Errorf("config.yaml : %s", cm.Data["config.yaml"])
		}
		got := &v1alpha1.Informer{}
		_ = get(got, "longhorn-system", "informer")
		if got.Status.ReportURL != "http://autre-backend.pra.svc.cluster.local:8080/api/v2/inventory?system_id=longhorn-system" {
			return fmt.Errorf("URL au statut : %s", got.Status.ReportURL)
		}
		return nil
	})

	// Planification : celle de la configuration, puis imposée à cet Informer.
	if inf.Status.Schedule != "15 4 * * * (Europe/Paris)" {
		t.Errorf("planification au statut : %q", inf.Status.Schedule)
	}

	// Version imposée à un seul Informer.
	_ = get(inf, "longhorn-system", "informer")
	inf.Spec.Version = "1.1.0"
	inf.Spec.Schedule = "0 */6 * * *"
	inf.Spec.TimeZone = "UTC"
	if err := k8s.Update(ctx, inf); err != nil {
		t.Fatal(err)
	}
	eventually(t, "surcharge de version et de planification", func() error {
		if img := cronImage(t, "longhorn-system", "informer"); img != "ghcr.io/drp-safe/informer:1.1.0" {
			return fmt.Errorf("image %s", img)
		}
		cj := &batchv1.CronJob{}
		_ = get(cj, "longhorn-system", "informer")
		if cj.Spec.Schedule != "0 */6 * * *" || cj.Spec.TimeZone == nil || *cj.Spec.TimeZone != "UTC" {
			return fmt.Errorf("planification %q %v", cj.Spec.Schedule, cj.Spec.TimeZone)
		}
		return nil
	})

	// Rotation du jeton central : recopiée.
	tok := &corev1.Secret{}
	_ = get(tok, operatorNS, "informer-token")
	tok.Data["REPORT_TOKEN"] = []byte("jeton-2")
	if err := k8s.Update(ctx, tok); err != nil {
		t.Fatal(err)
	}
	eventually(t, "rotation du jeton", func() error {
		s := &corev1.Secret{}
		_ = get(s, "longhorn-system", "informer-token")
		if string(s.Data["REPORT_TOKEN"]) != "jeton-2" {
			return fmt.Errorf("jeton %q", s.Data["REPORT_TOKEN"])
		}
		return nil
	})

	// Dérive : une modification à la main est réparée.
	cm := &corev1.ConfigMap{}
	_ = get(cm, "longhorn-system", "informer-settings")
	cm.Data["config.yaml"] = "bricolé"
	if err := k8s.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	eventually(t, "dérive réparée", func() error {
		_ = get(cm, "longhorn-system", "informer-settings")
		if !strings.Contains(cm.Data["config.yaml"], "base_url:") {
			return fmt.Errorf("config.yaml : %s", cm.Data["config.yaml"])
		}
		return nil
	})

	// Statut de la configuration : nombre d'Informer et adresses de l'API server.
	eventually(t, "statut de l'InformerConfig", func() error {
		_ = get(cfg, "", "default")
		c := meta.FindStatusCondition(cfg.Status.Conditions, ConditionReady)
		if cfg.Status.Informers != 1 || len(cfg.Status.APIServerEndpoints) == 0 || c == nil || c.Status != metav1.ConditionTrue {
			return fmt.Errorf("statut %+v", cfg.Status)
		}
		return nil
	})
}

func TestConflictWithUnmanagedObject(t *testing.T) {
	setupConfig(t, "default", "informer-token")
	namespace(t, "keycloak")
	// CronJob homonyme déployé par kustomize avant la migration.
	create(t, &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "informer", Namespace: "keycloak"},
		Spec: batchv1.CronJobSpec{Schedule: "0 3 * * *", JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever,
				Containers: []corev1.Container{{Name: "informer", Image: "ghcr.io/drp-safe/informer:1.0.1"}}}},
		}}},
	})
	create(t, informer("keycloak", "informer", ""))

	inf := ready(t, "keycloak", "informer", metav1.ConditionFalse, ReasonConflict)
	if c := meta.FindStatusCondition(inf.Status.Conditions, ConditionReady); !strings.Contains(c.Message, "CronJob keycloak/informer") {
		t.Errorf("message : %s", c.Message)
	}
	if img := cronImage(t, "keycloak", "informer"); img != "ghcr.io/drp-safe/informer:1.0.1" {
		t.Errorf("CronJob existant modifié : %s", img)
	}
	// Rien d'autre n'a été créé.
	if err := get(&corev1.ServiceAccount{}, "keycloak", "informer"); !apierrors.IsNotFound(err) {
		t.Errorf("ServiceAccount créé malgré le conflit : %v", err)
	}

	// Le CronJob kustomize retiré, l'Informer prend le relais (relance par
	// une modification de l'Informer).
	cj := &batchv1.CronJob{}
	_ = get(cj, "keycloak", "informer")
	if err := k8s.Delete(context.Background(), cj); err != nil {
		t.Fatal(err)
	}
	_ = get(inf, "keycloak", "informer")
	inf.Spec.Schedule = "30 4 * * *"
	if err := k8s.Update(context.Background(), inf); err != nil {
		t.Fatal(err)
	}
	ready(t, "keycloak", "informer", metav1.ConditionTrue, ReasonDeployed)
}

func TestInvalidSpecAndMissingConfig(t *testing.T) {
	ctx := context.Background()
	setupConfig(t, "default", "informer-token")
	namespace(t, "backup")

	bad := informer("backup", "informer", "")
	bad.Spec.Images = v1alpha1.ImageFilter{Include: []string{"postgres"}, Exclude: []string{"docker.io/library/postgres"}}
	create(t, bad)
	inf := ready(t, "backup", "informer", metav1.ConditionFalse, ReasonInvalidSpec)
	if err := get(&batchv1.CronJob{}, "backup", "informer"); !apierrors.IsNotFound(err) {
		t.Errorf("CronJob créé malgré une configuration invalide : %v", err)
	}
	// Planification invalide : refusée avant d'atteindre l'API.
	inf.Spec.Images.Include = nil
	inf.Spec.Schedule = "chaque nuit"
	if err := k8s.Update(ctx, inf); err != nil {
		t.Fatal(err)
	}
	inf = ready(t, "backup", "informer", metav1.ConditionFalse, ReasonInvalidSpec)
	if c := meta.FindStatusCondition(inf.Status.Conditions, ConditionReady); !strings.Contains(c.Message, "planification") {
		t.Errorf("message : %s", c.Message)
	}
	inf.Spec.Schedule = ""
	if err := k8s.Update(ctx, inf); err != nil {
		t.Fatal(err)
	}
	ready(t, "backup", "informer", metav1.ConditionTrue, ReasonDeployed)

	// Configuration absente, puis créée : l'Informer se déploie seul.
	namespace(t, "glitchtip")
	create(t, informer("glitchtip", "informer", "staging"))
	ready(t, "glitchtip", "informer", metav1.ConditionFalse, ReasonConfigNotFound)
	setupConfig(t, "staging", "informer-token-staging")
	ready(t, "glitchtip", "informer", metav1.ConditionTrue, ReasonDeployed)
}

// Forme 1.0.0 (chemin et query sur l'Informer) toujours acceptée ; une clé
// à la fois dans cette query et dans reportParams est refusée.
func TestLegacyReportPath(t *testing.T) {
	ctx := context.Background()
	setupConfig(t, "default", "informer-token")
	namespace(t, "legacy")
	old := &v1alpha1.Informer{
		ObjectMeta: metav1.ObjectMeta{Name: "informer", Namespace: "legacy"},
		Spec:       v1alpha1.InformerSpec{ReportPath: "/api/webhooks/image-inventory?system_id=ancien"},
	}
	create(t, old)
	inf := ready(t, "legacy", "informer", metav1.ConditionTrue, ReasonDeployed)
	// La configuration default est partagée : seule la fin de l'URL compte ici.
	if !strings.HasSuffix(inf.Status.ReportURL, ":8080/api/webhooks/image-inventory?system_id=ancien") {
		t.Errorf("URL : %s", inf.Status.ReportURL)
	}
	inf.Spec.ReportParams = map[string]string{"system_id": "nouveau"}
	if err := k8s.Update(ctx, inf); err != nil {
		t.Fatal(err)
	}
	inf = ready(t, "legacy", "informer", metav1.ConditionFalse, ReasonInvalidSpec)
	if c := meta.FindStatusCondition(inf.Status.Conditions, ConditionReady); !strings.Contains(c.Message, "system_id") {
		t.Errorf("message : %s", c.Message)
	}
}

func TestCRDValidation(t *testing.T) {
	cfg := &v1alpha1.InformerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "deux-destinations"},
		Spec: v1alpha1.InformerConfigSpec{
			Version: "1.1.0", ReportBaseURL: "https://a.example.com",
			TokenSecretRef: v1alpha1.SecretKeyRef{Name: "t"},
			Destination: v1alpha1.Destination{
				InCluster: &v1alpha1.InClusterDestination{Namespace: "pra", PodSelector: map[string]string{"a": "b"}, Port: 1},
				External:  &v1alpha1.ExternalDestination{CIDRs: []string{"203.0.113.1/32"}},
			},
		},
	}
	if err := k8s.Create(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "exactement un") {
		t.Errorf("deux destinations acceptées : %v", err)
	}
	cfg.Name, cfg.Spec.Destination.External = "url-invalide", nil
	cfg.Spec.ReportBaseURL = "pra-backend:8080"
	if err := k8s.Create(context.Background(), cfg); err == nil {
		t.Error("URL de base sans schéma acceptée")
	}
	namespace(t, "cle-vide")
	inf := informer("cle-vide", "informer", "")
	inf.Spec.ReportParams = map[string]string{"": "x"}
	if err := k8s.Create(context.Background(), inf); err == nil || !strings.Contains(err.Error(), "clé de paramètre vide") {
		t.Errorf("clé de paramètre vide acceptée : %v", err)
	}
}

// Les objets du cache ne portent que le label de l'opérateur : un objet sans
// label reste invisible pour lui, d'où la lecture sans cache des conflits.
func TestManagedLabelValue(t *testing.T) {
	if resources.ManagedByValue != "informer-operator" {
		t.Fatal("la valeur du label conditionne le cache : la changer rend les objets existants invisibles")
	}
}
