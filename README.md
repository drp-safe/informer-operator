# informer-operator

Opérateur Kubernetes, écrit en Go (controller-runtime), qui déploie et tient à
jour des instances de [informer](https://github.com/drp-safe/informer) : un
CronJob par namespace qui inventorie les images de ses pods et les envoie à une
API.

Pour chaque ressource `Informer`, l'opérateur crée dans son namespace :
- le **CronJob** ;
- la **NetworkPolicy** ;
- la **ConfigMap** (`config.yaml` d'informer) ;
- le **Secret** du jeton ;
- la **ServiceAccount**, avec son **Role** et son **RoleBinding** (`list pods`).

Tout se pilote avec `kubectl`.

## Ressources

| Ressource | Portée | Rôle |
|---|---|---|
| `InformerConfig` (`infcfg`) | cluster | Réglages communs : version d'informer, URL de base, jeton, planification par défaut, flux réseau vers l'API destinataire. |
| `Informer` (`inf`) | namespace | Un inventaire du namespace où il est créé : paramètres d'URL, filtrage des images, surcharges éventuelles. |

Exemples commentés : [config/samples/](config/samples/).

### URL d'envoi

L'URL du POST est composée par l'opérateur :

```
InformerConfig.reportBaseURL + InformerConfig.reportPath + ?Informer.reportParams
http://pra-backend.pra.svc.cluster.local:8080 + /api/webhooks/image-inventory + ?system_id=4421eea5-…
```

- `reportParams` est une map clé/valeur, encodée par l'opérateur. Les clés sont triées, donc le résultat est stable.
- Un `Informer` peut porter son propre `reportPath`, qui remplace celui de la configuration. Sa query éventuelle est conservée : c'est la forme des versions 1.0.x, toujours acceptée.
- Une même clé présente à la fois dans cette query et dans `reportParams` est refusée (`InvalidSpec`).

L'URL effective est affichée par `kubectl get informers -A -o wide`.

## Opérations courantes

```sh
# Lister les informers, leur version, leur planification et leur dernière exécution
kubectl get informers -A
kubectl get informers -A -o wide          # ajoute l'URL complète du POST

# Mettre TOUS les informers d'une configuration à une nouvelle version
kubectl patch infcfg default --type merge -p '{"spec":{"version":"1.2.0"}}'

# Changer l'URL de base ou le chemin du report pour tous
kubectl patch infcfg default --type merge -p '{"spec":{"reportBaseURL":"https://inventory.example.com"}}'
kubectl patch infcfg default --type merge -p '{"spec":{"reportPath":"/api/webhooks/image-inventory"}}'

# Changer la période d'exécution : pour tous, ou pour un seul
kubectl patch infcfg default --type merge -p '{"spec":{"schedule":"0 3 * * *"}}'
kubectl -n backup patch informer informer --type merge -p '{"spec":{"schedule":"0 */6 * * *","timeZone":"UTC"}}'

# Garder un informer sur une version précise, ou le suspendre
kubectl -n backup patch informer informer --type merge -p '{"spec":{"version":"1.1.0"}}'
kubectl -n backup patch informer informer --type merge -p '{"spec":{"suspend":true}}'

# Désinstaller : tous ses objets sont supprimés en cascade
kubectl -n backup delete informer informer

# Lancer une exécution tout de suite
kubectl -n backup create job --from=cronjob/informer informer-manuel
```

Le jeton se change dans un seul Secret, celui du namespace de l'opérateur que
référence `tokenSecretRef`. L'opérateur recopie la nouvelle valeur dans chaque
namespace.

### Planification

`schedule` utilise le format cron standard à 5 champs (minute, heure, jour,
mois, jour de semaine). Exemples :
- `"15 4 * * *"` : chaque jour à 4 h 15 ;
- `"0 */6 * * *"` : toutes les 6 heures ;
- `"@daily"` ou `"@every 6h"`.

`timeZone` prend un fuseau IANA (`Europe/Paris`, `UTC`…). Les deux champs se
règlent dans `InformerConfig`, et chaque `Informer` peut les surcharger.
L'opérateur valide l'expression et le fuseau avant de les appliquer.

## État et diagnostic

`kubectl get informers -A` affiche deux conditions distinctes :

| Colonne | Signification |
|---|---|
| `READY` / `REASON` | L'opérateur a-t-il pu **déployer** les objets ? |
| `LAST RUN` | Issue du **dernier Job** : `Succeeded`, `Failed` ou `Running`. |

Valeurs possibles de `REASON` :

| Raison | Cause | Que faire |
|---|---|---|
| `Deployed` | Tout est en place. | — |
| `ConfigNotFound` | L'`InformerConfig` de `configRef` n'existe pas. | La créer : l'Informer se déploie alors tout seul. |
| `TokenNotFound` | Secret ou clé du jeton absent dans le namespace de l'opérateur. | Créer le Secret. |
| `InvalidSpec` | Configuration refusée **avant** déploiement. Causes possibles : image dans `include` et `exclude`, tag ou digest dans une liste, planification ou fuseau invalide, `reportPath` absolu, clé à la fois dans la query de `reportPath` et dans `reportParams`, ni chemin ni paramètres. | Corriger d'après le message (`kubectl describe informer`). Rien n'est modifié tant que ce n'est pas fait. |
| `Conflict` | Un objet de même nom existe déjà et n'appartient pas à cet Informer, par exemple un CronJob déployé par kustomize. | L'opérateur ne l'écrase jamais : supprimer l'objet, ou renommer l'Informer. |
| `APIServerUnknown` | Aucune adresse prête dans l'EndpointSlice `default/kubernetes`. | Nouvel essai automatique chaque minute. |
| `ApplyFailed` | Refus de l'API server. | Voir le message ; nouvel essai automatique. |

`READY=True` avec `LAST RUN=Failed` signifie que le déploiement est correct
mais que l'envoi échoue. Les causes les plus probables sont une règle d'entrée
de l'API destinataire, un jeton refusé ou une URL fausse.
`kubectl logs -n <ns> job/<job>` donne le détail.

## Réseau

### NetworkPolicy de chaque informer (générée)

Aucune entrée n'est permise. En sortie, la politique ouvre trois flux :

1. **DNS** : pods CoreDNS de `kube-system`, port 53.
2. **API server** : ses adresses réelles, lues **dynamiquement** dans
   l'EndpointSlice `default/kubernetes`. Si un nœud du plan de contrôle
   change, toutes les politiques sont mises à jour.
3. **Destinataire** : la `destination` de l'`InformerConfig`.
   - `inCluster` : namespace, sélecteur de pods et **port du conteneur** (pas
     celui du Service : la règle s'évalue après traduction d'adresse).
   - `external` : CIDR et port (443 par défaut).
     ⚠️ Si le nom de l'API résout vers une IP de **nœud** de ce cluster, Envoy
     redirige le port 443 vers 10443 avant l'évaluation de la règle. Il faut
     alors les IP des nœuds et le port **10443**. Pour une API du cluster,
     préférer `inCluster`.

Les pods portent `app=informer` et les `podLabels` de la configuration. **La
règle d'entrée de l'API destinataire doit les admettre**. Dans le cluster DRP
Safe, le backend `pra` exige `app=informer` **et** `env=production`, ainsi que
la présence du namespace dans sa liste
(`k8s/pra/prod/networkpolicy-backend.yaml`). Sans cela, `LAST RUN` passe à
`Failed`.

### NetworkPolicy de l'opérateur

L'opérateur ne parle qu'à l'API server. Ses adresses sont figées dans l'overlay
d'installation ([config/samples/overlay/](config/samples/overlay/)) :

```sh
kubectl get endpointslices -n default -l kubernetes.io/service-name=kubernetes
```

Si ces adresses sont fausses, l'opérateur ne voit plus rien, sans erreur
visible côté Informer. Sa sonde de disponibilité (`/readyz`) interroge donc
réellement l'API server, et le pod sort de l'état *Ready*. C'est ce qu'il faut
surveiller (voir plus bas).

## Installation

```sh
cp config/samples/overlay/informer.secrets.env.example config/samples/overlay/informer.secrets.env
# renseigner REPORT_TOKEN, le tag d'image et les adresses de l'API server de l'overlay
kubectl apply -k config/samples/overlay/
# une fois la CRD enregistrée (elle ne l'est pas encore au premier apply) :
kubectl apply -f config/samples/informerconfig.yaml
```

Pour un overlay hébergé dans un autre dépôt :
`https://github.com/drp-safe/informer-operator//config/default?ref=vX.Y.Z`.

### Migration depuis les CronJobs kustomize

Un `Informer` qui porte le même nom que des objets existants passe en
`Conflict` et ne les touche pas. Pour basculer un namespace :
1. supprimer les objets kustomize (CronJob, NetworkPolicy, ConfigMap, Secret,
   ServiceAccount, Role, RoleBinding `informer*`) ;
2. créer l'`Informer` : l'opérateur reprend la main au prochain changement.

## Supervision

| Ce qui casse | Signal | PromQL (kube-state-metrics) |
|---|---|---|
| Opérateur coupé de l'API server | pod non *Ready* | `kube_deployment_status_replicas_available{namespace="informer-operator",deployment="informer-operator"} < 1` |
| Envoi d'un informer en échec | plus de succès depuis plus d'un jour | `(time() - kube_cronjob_status_last_successful_time{cronjob="informer"}) / 3600 > 26` |

## Sécurité

- **Cache.** Il est limité aux objets que l'opérateur a créés (label
  `app.kubernetes.io/managed-by=informer-operator`), aux Secrets de son propre
  namespace et à l'EndpointSlice de l'API server. L'opérateur ne garde donc pas
  en mémoire tous les Secrets du cluster.
- **Droits.** Le ClusterRole lui permet de gérer Secrets, ConfigMaps, CronJobs,
  NetworkPolicies, ServiceAccounts, Roles et RoleBindings dans tous les
  namespaces, ce qu'exige un Informer créable n'importe où. Il comprend aussi
  `list pods` : Kubernetes n'autorise à accorder un droit dans un Role qu'à qui
  le détient déjà.
- **Conteneurs.** Ils tournent sans root, avec un système de fichiers en
  lecture seule et sans aucune capacité.

## Développement

```sh
make generate manifests   # après toute modification d'un marqueur +kubebuilder
make test                 # tests unitaires + contrôleur sur un vrai serveur d'API (envtest)
make e2e                  # cluster kind + Calico jetable : déploiement, exécution réelle,
                          # NetworkPolicy, montée de version, désinstallation
make docker               # image multi-architecture (amd64, arm64)
```

`make e2e` utilise Calico, parce que kindnet n'applique pas les NetworkPolicy.
Le script vérifie d'abord, avec une politique témoin, que le cluster les
applique réellement.

## Publication

Chaque merge sur `main` passe par semantic-release : les commits conventionnels
déterminent la version. L'image multi-architecture est ensuite publiée sur
`ghcr.io/drp-safe/informer-operator:<version>`.

## Licence

Apache 2.0 : voir [LICENSE](LICENSE).
