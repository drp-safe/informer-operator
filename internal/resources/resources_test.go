package resources

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
)

func input() Input {
	return Input{
		Informer: &v1alpha1.Informer{
			ObjectMeta: metav1.ObjectMeta{Name: "informer", Namespace: "longhorn-system", UID: "uid-1"},
			Spec: v1alpha1.InformerSpec{
				ReportParams: map[string]string{"system_id": "42"},
				Images:       v1alpha1.ImageFilter{Exclude: []string{"busybox"}},
			},
		},
		Config: &v1alpha1.InformerConfig{
			ObjectMeta: metav1.ObjectMeta{Name: "default"},
			Spec: v1alpha1.InformerConfigSpec{
				Image:         "ghcr.io/drp-safe/informer",
				Version:       "1.1.0",
				ReportBaseURL: "http://pra-backend.pra.svc.cluster.local:8080",
				ReportPath:    "/api/webhooks/image-inventory",
				AllowInsecure: true,
				Schedule:      "15 4 * * *",
				TimeZone:      "Europe/Paris",
				PodLabels:     map[string]string{"env": "production", "app": "écrasé"},
				Destination: v1alpha1.Destination{InCluster: &v1alpha1.InClusterDestination{
					Namespace: "pra", PodSelector: map[string]string{"app": "pra-backend"}, Port: 8080,
				}},
			},
		},
		Token: []byte("jeton"),
		APIServer: []Endpoint{
			{Addr: netip.MustParseAddr("164.132.46.19"), Port: 6443},
			{Addr: netip.MustParseAddr("2001:db8::1"), Port: 6443},
		},
	}
}

func TestBuild(t *testing.T) {
	d, err := Build(input())
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != "1.1.0" || d.ReportURL != "http://pra-backend.pra.svc.cluster.local:8080/api/webhooks/image-inventory?system_id=42" {
		t.Errorf("version %q, URL %q", d.Version, d.ReportURL)
	}

	// Tous les objets appartiennent à l'Informer (suppression en cascade) et
	// portent le label que voit le cache.
	for _, o := range []struct {
		name   string
		labels map[string]string
		owner  string
	}{
		{*d.ServiceAccount.Name, d.ServiceAccount.Labels, string(*d.ServiceAccount.OwnerReferences[0].UID)},
		{*d.Role.Name, d.Role.Labels, string(*d.Role.OwnerReferences[0].UID)},
		{*d.RoleBinding.Name, d.RoleBinding.Labels, string(*d.RoleBinding.OwnerReferences[0].UID)},
		{*d.Secret.Name, d.Secret.Labels, string(*d.Secret.OwnerReferences[0].UID)},
		{*d.ConfigMap.Name, d.ConfigMap.Labels, string(*d.ConfigMap.OwnerReferences[0].UID)},
		{*d.NetworkPolicy.Name, d.NetworkPolicy.Labels, string(*d.NetworkPolicy.OwnerReferences[0].UID)},
		{*d.CronJob.Name, d.CronJob.Labels, string(*d.CronJob.OwnerReferences[0].UID)},
	} {
		if o.labels[ManagedByLabel] != ManagedByValue || o.owner != "uid-1" {
			t.Errorf("%s : labels %v, propriétaire %q", o.name, o.labels, o.owner)
		}
	}

	if string(d.Secret.Data["REPORT_TOKEN"]) != "jeton" {
		t.Error("jeton non recopié")
	}

	// config.yaml au format d'informer.
	var fc fileConfig
	if err := yaml.UnmarshalStrict([]byte(d.ConfigMap.Data["config.yaml"]), &fc); err != nil {
		t.Fatal(err)
	}
	if fc.Report.BaseURL != "http://pra-backend.pra.svc.cluster.local:8080" || fc.Report.Path != "/api/webhooks/image-inventory?system_id=42" ||
		len(fc.Images.Exclude) != 1 || fc.Images.Include == nil {
		t.Errorf("config.yaml = %+v", fc)
	}

	spec := d.CronJob.Spec
	pod := spec.JobTemplate.Spec.Template
	c := pod.Spec.Containers[0]
	if *c.Image != "ghcr.io/drp-safe/informer:1.1.0" || *spec.Schedule != "15 4 * * *" || *spec.TimeZone != "Europe/Paris" || *spec.Suspend {
		t.Errorf("CronJob : image %s, planification %s", *c.Image, *spec.Schedule)
	}
	// app=informer prime sur un podLabels contradictoire : la NetworkPolicy le vise.
	if pod.Labels["app"] != "informer" || pod.Labels["env"] != "production" || pod.Labels[InstanceLabel] != "informer" {
		t.Errorf("labels du pod : %v", pod.Labels)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		if e.Value != nil {
			env[*e.Name] = *e.Value
		} else {
			env[*e.Name] = "secret:" + *e.ValueFrom.SecretKeyRef.Name
		}
	}
	if env["TARGET_NAMESPACE"] != "longhorn-system" || env["REPORT_ALLOW_INSECURE"] != "true" ||
		env["CONFIG_FILE"] != "/etc/informer/config.yaml" || env["REPORT_TOKEN"] != "secret:informer-token" {
		t.Errorf("env : %v", env)
	}
	if !*pod.Spec.SecurityContext.RunAsNonRoot || *c.SecurityContext.AllowPrivilegeEscalation || !*c.SecurityContext.ReadOnlyRootFilesystem {
		t.Error("durcissement du pod perdu")
	}
}

func TestBuildNetworkPolicy(t *testing.T) {
	d, err := Build(input())
	if err != nil {
		t.Fatal(err)
	}
	np := d.NetworkPolicy.Spec
	if np.PodSelector.MatchLabels["app"] != "informer" || np.PodSelector.MatchLabels[InstanceLabel] != "informer" {
		t.Errorf("podSelector %v", np.PodSelector.MatchLabels)
	}
	if len(np.PolicyTypes) != 2 || len(np.Ingress) != 0 || len(np.Egress) != 3 {
		t.Fatalf("types %v, %d entrées, %d sorties", np.PolicyTypes, len(np.Ingress), len(np.Egress))
	}
	// DNS : le sélecteur de namespace ne doit porter QUE le nom (piège du
	// label injecté par kustomize, ici sans objet mais vérifié).
	dns := np.Egress[0].To[0]
	if len(dns.NamespaceSelector.MatchLabels) != 1 || dns.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kube-system" {
		t.Errorf("DNS : %v", dns.NamespaceSelector.MatchLabels)
	}
	// API server : IP réelles en /32 et /128, port 6443 (après DNAT).
	api := np.Egress[1]
	if len(api.To) != 2 || *api.To[0].IPBlock.CIDR != "164.132.46.19/32" || *api.To[1].IPBlock.CIDR != "2001:db8::1/128" ||
		len(api.Ports) != 1 || api.Ports[0].Port.IntVal != 6443 {
		t.Errorf("API server : %+v", api)
	}
	// Destination interne : pods du backend, port du conteneur.
	dest := np.Egress[2]
	if dest.To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "pra" ||
		dest.To[0].PodSelector.MatchLabels["app"] != "pra-backend" || dest.Ports[0].Port.IntVal != 8080 {
		t.Errorf("destination : %+v", dest)
	}

	in := input()
	in.Config.Spec.Destination = v1alpha1.Destination{External: &v1alpha1.ExternalDestination{CIDRs: []string{"203.0.113.10/32"}}}
	d, err = Build(in)
	if err != nil {
		t.Fatal(err)
	}
	ext := d.NetworkPolicy.Spec.Egress[2]
	if *ext.To[0].IPBlock.CIDR != "203.0.113.10/32" || ext.Ports[0].Port.IntVal != 443 {
		t.Errorf("destination externe : %+v", ext)
	}
}

func TestBuildOverrides(t *testing.T) {
	in := input()
	in.Informer.Spec.Version = "1.0.1"
	in.Informer.Spec.Schedule = "0 * * * *"
	in.Informer.Spec.TimeZone = "UTC"
	in.Informer.Spec.Suspend = true
	d, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != "1.0.1" || *d.CronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image != "ghcr.io/drp-safe/informer:1.0.1" ||
		*d.CronJob.Spec.Schedule != "0 * * * *" || *d.CronJob.Spec.TimeZone != "UTC" || d.Schedule != "0 * * * * (UTC)" ||
		!*d.CronJob.Spec.Suspend {
		t.Errorf("surcharges ignorées : %+v", d.CronJob.Spec)
	}
}

// Forme 1.0.0 : chemin et query portés par l'Informer, sans reportParams.
// Elle reste acceptée et prime sur le chemin de la configuration.
func TestBuildLegacyReportPath(t *testing.T) {
	in := input()
	in.Informer.Spec.ReportParams = nil
	in.Informer.Spec.ReportPath = "/api/webhooks/image-inventory?system_id=42"
	in.Config.Spec.ReportPath = "/ignore"
	d, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if d.ReportURL != "http://pra-backend.pra.svc.cluster.local:8080/api/webhooks/image-inventory?system_id=42" {
		t.Errorf("URL %q", d.ReportURL)
	}
}

func TestBuildErrors(t *testing.T) {
	cases := map[string]func(*Input){
		"image dans les deux listes": func(in *Input) { in.Informer.Spec.Images.Include = []string{"docker.io/library/busybox"} },
		"tag dans une liste":         func(in *Input) { in.Informer.Spec.Images.Exclude = []string{"busybox:1.36"} },
		"complément absolu":          func(in *Input) { in.Informer.Spec.ReportPath = "https://ailleurs/api" },
		"chemin commun absolu":       func(in *Input) { in.Config.Spec.ReportPath = "https://ailleurs/api" },
		"paramètre en double": func(in *Input) {
			in.Informer.Spec.ReportPath = "/api/webhooks/image-inventory?system_id=43"
		},
		"ni chemin ni paramètres": func(in *Input) {
			in.Config.Spec.ReportPath = ""
			in.Informer.Spec.ReportParams = nil
		},
		"planification invalide":   func(in *Input) { in.Informer.Spec.Schedule = "toutes les heures" },
		"planification à 6 champs": func(in *Input) { in.Config.Spec.Schedule = "0 15 4 * * *" },
		"TZ dans l'expression":     func(in *Input) { in.Informer.Spec.Schedule = "TZ=UTC 0 4 * * *" },
		"fuseau inconnu":           func(in *Input) { in.Informer.Spec.TimeZone = "Europe/Atlantide" },
	}
	for name, mutate := range cases {
		in := input()
		mutate(&in)
		_, err := Build(in)
		var invalid InvalidSpecError
		if !errors.As(err, &invalid) {
			t.Errorf("%s : InvalidSpecError attendue, obtenu %v", name, err)
		}
	}

	in := input()
	in.APIServer = nil
	_, err := Build(in)
	var invalid InvalidSpecError
	if err == nil || errors.As(err, &invalid) || !strings.Contains(err.Error(), "API server") {
		t.Errorf("sans adresses d'API server : erreur passagère attendue, obtenu %v", err)
	}
}

func TestBuildScheduleForms(t *testing.T) {
	for _, sched := range []string{"*/30 * * * *", "0 2 * * 1-5", "@daily", "@every 6h"} {
		in := input()
		in.Informer.Spec.Schedule = sched
		if _, err := Build(in); err != nil {
			t.Errorf("%q refusée : %v", sched, err)
		}
	}
}
