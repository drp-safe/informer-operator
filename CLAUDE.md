Les règles communes (Git, commits, PR, SOPS, sécurité, langues) sont définies dans ../CLAUDE.md.

- Commits conventionnels obligatoires (`feat:`, `fix:`, `ci:`, `docs:`…) : semantic-release en déduit la version.
- Après toute modification d'un marqueur `+kubebuilder` (types de `api/`, RBAC des contrôleurs) : `make generate manifests`. La CI échoue si le code généré n'est pas à jour.
- Toute modification d'une NetworkPolicy (`config/manager/networkpolicy.yaml`, ou celle générée par `internal/resources`) passe par l'agent `k8s-netpol-reviewer` avant la PR, puis par `make e2e` : son essai réseau tourne sous Calico, kindnet n'appliquant pas les NetworkPolicy.
- Le conteneur ne tourne jamais en root (`USER appuser` dans le Dockerfile).
