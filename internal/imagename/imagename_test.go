package imagename

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"postgres":                         "docker.io/library/postgres",
		"docker.io/postgres":               "docker.io/library/postgres",
		"index.docker.io/library/postgres": "docker.io/library/postgres",
		"bitnami/redis":                    "docker.io/bitnami/redis",
		"registry:5000/app":                "registry:5000/app",
		"ghcr.io/Acme/App":                 "ghcr.io/acme/app",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q ; attendu %q", in, got, want)
		}
	}
}

func TestCheckLists(t *testing.T) {
	if err := CheckLists([]string{"ghcr.io/acme/app"}, []string{"busybox"}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		inc, exc []string
		want     string
	}{
		"doublon normalisé": {[]string{"postgres"}, []string{"docker.io/library/postgres"}, "à la fois"},
		"tag":               {[]string{"postgres:15"}, nil, "tag inutile"},
		"digest":            {nil, []string{"app@sha256:ab"}, "digest inutile"},
		"vide":              {nil, []string{" "}, "vide"},
	} {
		if err := CheckLists(c.inc, c.exc); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s : erreur contenant %q attendue, obtenu %v", name, c.want, err)
		}
	}
}

func TestJoinURL(t *testing.T) {
	for _, c := range []struct{ base, sub, want string }{
		{"http://pra-backend.pra.svc.cluster.local:8080", "/api/webhooks/image-inventory?system_id=42",
			"http://pra-backend.pra.svc.cluster.local:8080/api/webhooks/image-inventory?system_id=42"},
		{"https://h/root?k=v", "api?a=1", "https://h/root/api?k=v&a=1"},
	} {
		if got, err := JoinURL(c.base, c.sub); err != nil || got != c.want {
			t.Errorf("JoinURL(%q, %q) = %q, %v", c.base, c.sub, got, err)
		}
	}
	if _, err := JoinURL("https://h", "https://autre/api"); err == nil {
		t.Error("complément absolu accepté")
	}
}

func TestReportSuffix(t *testing.T) {
	for _, c := range []struct {
		name, cfg, inf string
		params         map[string]string
		want           string
	}{
		{"chemin commun + paramètres", "/api/webhooks/image-inventory", "", map[string]string{"system_id": "42"},
			"/api/webhooks/image-inventory?system_id=42"},
		{"chemin de l'Informer prioritaire", "/commun", "/propre", map[string]string{"a": "1"}, "/propre?a=1"},
		{"forme 1.0.0", "", "/api?system_id=42", nil, "/api?system_id=42"},
		{"query du chemin + paramètres", "/api?v=2", "", map[string]string{"system_id": "42"}, "/api?system_id=42&v=2"},
		{"encodage", "/api", "", map[string]string{"q": "a b&c=d/é"}, "/api?q=a+b%26c%3Dd%2F%C3%A9"},
		{"ordre stable", "/api", "", map[string]string{"z": "1", "a": "2", "m": "3"}, "/api?a=2&m=3&z=1"},
		{"chemin seul", "/api", "", nil, "/api"},
		{"espaces autour", " /api ", "  ", map[string]string{"k": "v"}, "/api?k=v"},
	} {
		got, err := ReportSuffix(c.cfg, c.inf, c.params)
		if err != nil || got != c.want {
			t.Errorf("%s : %q, %v ; attendu %q", c.name, got, err, c.want)
		}
	}
	for name, c := range map[string]struct {
		cfg, inf string
		params   map[string]string
		msg      string
	}{
		"absolu":        {"https://autre/api", "", nil, "invalide"},
		"fragment":      {"/api#x", "", nil, "invalide"},
		"clé en double": {"", "/api?system_id=1", map[string]string{"system_id": "2"}, "system_id"},
		"clé vide":      {"/api", "", map[string]string{"": "x"}, "clé vide"},
		"rien du tout":  {"", "", nil, "incomplète"},
	} {
		if _, err := ReportSuffix(c.cfg, c.inf, c.params); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s : erreur contenant %q attendue, obtenu %v", name, c.msg, err)
		}
	}
}
