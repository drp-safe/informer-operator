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
