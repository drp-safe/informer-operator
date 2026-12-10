// Package imagename reproduit les règles de drp-safe/informer sur les listes de
// filtrage (internal/inventory et internal/config de ce dépôt, non importables)
// pour refuser une configuration invalide AVANT de la déployer : informer la
// refuserait à chaque exécution du Job, et l'échec ne se verrait que là.
package imagename

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Normalize ramène un nom d'image (sans tag) à sa forme complète :
// `postgres` = `library/postgres` = `docker.io/library/postgres`.
func Normalize(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	first, rest, hasSlash := strings.Cut(name, "/")
	if !hasSlash || !(strings.ContainsAny(first, ".:") || first == "localhost") {
		first, rest = "docker.io", name
	}
	if first == "index.docker.io" || first == "registry-1.docker.io" {
		first = "docker.io"
	}
	if first == "docker.io" && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	return first + "/" + rest
}

// Validate vérifie une entrée de liste : un nom d'image seul, sans tag ni digest.
func Validate(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("nom d'image vide")
	}
	if strings.Contains(name, "@") {
		return fmt.Errorf("%q : digest inutile, le filtrage porte sur le nom de l'image", name)
	}
	if strings.LastIndex(name, ":") > strings.LastIndex(name, "/") {
		return fmt.Errorf("%q : tag inutile, le filtrage porte sur le nom de l'image", name)
	}
	return nil
}

// CheckLists valide les deux listes et refuse une image présente dans les deux.
func CheckLists(include, exclude []string) error {
	excluded := map[string]bool{}
	for _, n := range exclude {
		if err := Validate(n); err != nil {
			return fmt.Errorf("images.exclude : %w", err)
		}
		excluded[Normalize(n)] = true
	}
	var both []string
	seen := map[string]bool{}
	for _, n := range include {
		if err := Validate(n); err != nil {
			return fmt.Errorf("images.include : %w", err)
		}
		norm := Normalize(n)
		if excluded[norm] && !seen[norm] {
			both = append(both, norm)
		}
		seen[norm] = true
	}
	if len(both) > 0 {
		return fmt.Errorf("image(s) à la fois dans images.include et images.exclude : %s", strings.Join(both, ", "))
	}
	return nil
}

// JoinURL ajoute le complément sub (chemin et query éventuelle) à base, comme
// informer le fera à l'exécution.
func JoinURL(base, sub string) (string, error) {
	b, err := url.Parse(base)
	if err != nil || b.Host == "" {
		return "", fmt.Errorf("URL de base invalide : %q", base)
	}
	ref, err := url.Parse(sub)
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.Fragment != "" {
		return "", fmt.Errorf("reportPath invalide : %q (chemin relatif à l'URL de base, query permise)", sub)
	}
	u := b.JoinPath(ref.Path)
	switch {
	case ref.RawQuery == "":
	case u.RawQuery == "":
		u.RawQuery = ref.RawQuery
	default:
		u.RawQuery += "&" + ref.RawQuery
	}
	return u.String(), nil
}

// ReportSuffix calcule le complément ajouté à l'URL de base : chemin de
// l'Informer s'il en a un, sinon celui de la configuration, puis les
// paramètres de l'Informer en query. Les clés sont triées : le résultat est
// stable d'une réconciliation à l'autre. Une clé présente à la fois dans la
// query du chemin et dans params est refusée plutôt qu'arbitrée.
func ReportSuffix(cfgPath, infPath string, params map[string]string) (string, error) {
	p := strings.TrimSpace(infPath)
	if p == "" {
		p = strings.TrimSpace(cfgPath)
	}
	ref, err := url.Parse(p)
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.Fragment != "" {
		return "", fmt.Errorf("reportPath invalide : %q (chemin relatif à l'URL de base, query permise)", p)
	}
	q := ref.Query()
	var dup []string
	for k, v := range params {
		if k == "" {
			return "", fmt.Errorf("reportParams : clé vide")
		}
		if q.Has(k) {
			dup = append(dup, k)
			continue
		}
		q.Set(k, v)
	}
	if len(dup) > 0 {
		sort.Strings(dup)
		return "", fmt.Errorf("paramètre(s) à la fois dans reportPath et reportParams : %s", strings.Join(dup, ", "))
	}
	if ref.Path == "" && len(q) == 0 {
		return "", fmt.Errorf("ni reportPath (configuration ou Informer) ni reportParams : URL d'envoi incomplète")
	}
	out := ref.Path
	if len(q) > 0 {
		out += "?" + q.Encode()
	}
	return out, nil
}
