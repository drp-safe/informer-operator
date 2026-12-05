#!/usr/bin/env bash
# Essai de bout en bout sur un cluster kind jetable, avec Calico : kindnet
# n'applique PAS les NetworkPolicy, et un essai sans elles ne prouve rien sur
# la règle de sortie générée par l'opérateur.
#
#   hack/e2e-kind.sh            # crée le cluster, déroule l'essai, le garde
#   KEEP=0 hack/e2e-kind.sh     # le supprime à la fin
#
# Prérequis : docker, kind, kubectl, curl. L'image d'informer est construite
# localement si INFORMER_SRC désigne un clone du dépôt informer (utile tant
# que l'image publiée n'existe pas pour l'architecture locale).
set -euo pipefail

CLUSTER=${CLUSTER:-informer-e2e}
CALICO=${CALICO:-v3.31.3}
INFORMER_VERSION=${INFORMER_VERSION:-1.1.0}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
# Chemin réel : sous macOS, /var est un lien vers /private/var et fausserait
# le chemin relatif donné à kustomize.
WORK=$(cd "$(mktemp -d)" && pwd -P)
export KUBECONFIG="$WORK/kubeconfig"
trap '[ "${KEEP:-1}" = 0 ] && kind delete cluster --name "$CLUSTER" >/dev/null 2>&1; rm -rf "$WORK"' EXIT

step() { printf '\n== %s\n' "$*"; }
fail() { echo "ÉCHEC : $*" >&2; exit 1; }

# probe <labels> <url> : OK si le pod de test joint l'URL, BLOQUÉ sinon.
probe() {
  kubectl -n demo delete pod probe --ignore-not-found >/dev/null
  kubectl -n demo run probe --restart=Never --image=busybox:1.36 --labels="$1" --command -- \
    sh -c "wget -q -T 4 -O /dev/null '$2' 2>/dev/null && echo OK || echo BLOQUÉ" >/dev/null
  kubectl -n demo wait --for=jsonpath='{.status.phase}'=Succeeded pod/probe --timeout=60s >/dev/null
  kubectl -n demo logs probe
}

step "cluster kind + Calico"
kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
cat > "$WORK/kind.yaml" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
  podSubnet: 192.168.0.0/16
EOF
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --config "$WORK/kind.yaml" >/dev/null
kubectl apply -f "https://raw.githubusercontent.com/projectcalico/calico/$CALICO/manifests/calico.yaml" >/dev/null
kubectl -n kube-system rollout status ds/calico-node --timeout=300s >/dev/null
kubectl wait --for=condition=Ready nodes --all --timeout=180s >/dev/null

step "images"
docker build -q -t ghcr.io/drp-safe/informer-operator:e2e "$ROOT" >/dev/null
kind load docker-image ghcr.io/drp-safe/informer-operator:e2e --name "$CLUSTER" >/dev/null
if [ -n "${INFORMER_SRC:-}" ]; then
  docker build -q -t "ghcr.io/drp-safe/informer:$INFORMER_VERSION" "$INFORMER_SRC" >/dev/null
  kind load docker-image "ghcr.io/drp-safe/informer:$INFORMER_VERSION" --name "$CLUSTER" >/dev/null
fi

step "faux backend (pra/pra-backend) et namespace inventorié (demo)"
kubectl create ns pra >/dev/null
kubectl -n pra create deployment pra-backend --image=mendhak/http-https-echo:39 --port=8080 >/dev/null
kubectl -n pra set env deployment/pra-backend HTTP_PORT=8080 >/dev/null
kubectl -n pra expose deployment pra-backend --port=8080 >/dev/null
kubectl create ns demo >/dev/null
kubectl -n demo create deployment web --image=nginx:1.27-alpine >/dev/null
kubectl -n demo expose deployment web --port=80 >/dev/null
kubectl -n demo create deployment outil --image=busybox:1.36 -- sleep 1d >/dev/null
for d in pra/pra-backend demo/web demo/outil; do
  kubectl -n "${d%/*}" rollout status "deploy/${d#*/}" --timeout=180s >/dev/null
done

step "témoin : ce cluster applique-t-il les NetworkPolicy ?"
cat <<'EOF' | kubectl apply -f - >/dev/null
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: temoin, namespace: demo}
spec:
  podSelector: {matchLabels: {app: temoin}}
  policyTypes: [Egress]
EOF
[ "$(probe app=temoin http://web.demo.svc.cluster.local/)" = BLOQUÉ ] || fail "NetworkPolicy non appliquées : l'essai réseau ne prouverait rien"
kubectl -n demo delete networkpolicy temoin >/dev/null
echo "oui"

step "opérateur"
API=$(kubectl get endpointslices -n default -l kubernetes.io/service-name=kubernetes -o jsonpath='{.items[0].endpoints[0].addresses[0]}')
mkdir -p "$WORK/overlay"
cat > "$WORK/overlay/kustomization.yaml" <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - $(python3 -c "import os;print(os.path.relpath('$ROOT/config/default','$WORK/overlay'))")
images:
  - name: ghcr.io/drp-safe/informer-operator
    newTag: e2e
secretGenerator:
  - name: informer-token
    namespace: informer-operator
    literals: [REPORT_TOKEN=jeton-e2e]
    options: {disableNameSuffixHash: true}
patches:
  - target: {kind: NetworkPolicy, name: informer-operator}
    patch: '[{"op":"replace","path":"/spec/egress/0/to","value":[{"ipBlock":{"cidr":"$API/32"}}]}]'
  - target: {kind: Deployment, name: informer-operator}
    patch: '[{"op":"add","path":"/spec/template/spec/containers/0/imagePullPolicy","value":"IfNotPresent"}]'
EOF
kubectl kustomize --load-restrictor LoadRestrictionsNone "$WORK/overlay" | kubectl apply -f - >/dev/null
# rollout attend la disponibilité, donc la sonde readyz qui joint l'API server :
# elle échoue si la NetworkPolicy de l'opérateur vise de mauvaises adresses.
kubectl -n informer-operator rollout status deploy/informer-operator --timeout=180s >/dev/null
sed "s/version: \"1.1.0\"/version: \"$INFORMER_VERSION\"/" "$ROOT/config/samples/informerconfig.yaml" | kubectl apply -f - >/dev/null
cat <<'EOF' | kubectl apply -f - >/dev/null
apiVersion: informer.drp-safe.com/v1alpha1
kind: Informer
metadata: {name: informer, namespace: demo}
spec:
  reportPath: /api/webhooks/image-inventory?system_id=e2e
  images: {exclude: [busybox]}
EOF
kubectl -n demo wait --for=condition=Ready informer/informer --timeout=60s >/dev/null
kubectl get informers -A

step "exécution du CronJob"
kubectl -n demo create job --from=cronjob/informer run-1 >/dev/null
kubectl -n demo wait --for=condition=complete job/run-1 --timeout=180s >/dev/null || { kubectl -n demo logs job/run-1 || true; fail "le Job a échoué"; }
kubectl -n demo logs job/run-1
logs=$(kubectl -n pra logs deploy/pra-backend --tail=500)
grep -q '"authorization": "Bearer jeton-e2e"' <<<"$logs" || fail "jeton absent de la requête"
grep -q 'POST /api/webhooks/image-inventory?system_id=e2e' <<<"$logs" || fail "URL inattendue"
grep -q '"image": "nginx"' <<<"$logs" || fail "nginx absent du listing"
! grep -q '"image": "busybox"' <<<"$logs" || fail "busybox aurait dû être exclue"
echo "reçu : URL, jeton et listing filtré conformes"
for _ in $(seq 30); do
  run=$(kubectl -n demo get informer informer -o jsonpath='{.status.conditions[?(@.type=="LastRun")].reason}')
  [ "$run" = Succeeded ] && break; sleep 1
done
[ "$run" = Succeeded ] || fail "condition LastRun = '$run'"
kubectl get informers -A

step "NetworkPolicy générée : backend permis, le reste bloqué"
[ "$(probe app=informer,app.kubernetes.io/instance=informer http://pra-backend.pra.svc.cluster.local:8080/)" = OK ] || fail "backend bloqué"
[ "$(probe app=informer,app.kubernetes.io/instance=informer http://web.demo.svc.cluster.local/)" = BLOQUÉ ] || fail "service non autorisé joignable"
echo "conforme"

step "montée de version globale"
kubectl patch infcfg default --type merge -p '{"spec":{"version":"9.9.9"}}' >/dev/null
for _ in $(seq 30); do
  img=$(kubectl -n demo get cronjob informer -o jsonpath='{.spec.jobTemplate.spec.template.spec.containers[0].image}')
  [ "$img" = ghcr.io/drp-safe/informer:9.9.9 ] && break; sleep 1
done
[ "$img" = ghcr.io/drp-safe/informer:9.9.9 ] || fail "version non propagée ($img)"
echo "$img"

step "désinstallation : suppression en cascade"
kubectl -n demo delete informer informer >/dev/null
for _ in $(seq 60); do
  left=$(kubectl -n demo get cronjob,networkpolicy,configmap,secret,serviceaccount,role,rolebinding \
    -l app.kubernetes.io/managed-by=informer-operator -o name 2>/dev/null | wc -l | tr -d ' ')
  [ "$left" = 0 ] && break; sleep 1
done
[ "$left" = 0 ] || fail "$left objet(s) restant(s) après suppression"
echo "plus aucun objet"

step "opérateur coupé de l'API server : il doit cesser d'être disponible"
good=$(kubectl -n informer-operator get networkpolicy informer-operator -o jsonpath='{.spec.egress[0].to[0].ipBlock.cidr}')
kubectl -n informer-operator patch networkpolicy informer-operator --type json \
  -p '[{"op":"replace","path":"/spec/egress/0/to/0/ipBlock/cidr","value":"192.0.2.1/32"}]' >/dev/null
# Une NetworkPolicy ne filtre que les NOUVELLES connexions (conntrack laisse
# vivre celle déjà ouverte) : on redémarre le pod, comme le ferait un
# déploiement ou la perte du nœud du plan de contrôle joint.
kubectl -n informer-operator delete pod -l app=informer-operator --wait=false >/dev/null
sleep 5
for _ in $(seq 90); do
  ready=$(kubectl -n informer-operator get deploy informer-operator -o jsonpath='{.status.readyReplicas}')
  [ -z "$ready" ] || [ "$ready" = 0 ] && break; sleep 1
done
[ -z "$ready" ] || [ "$ready" = 0 ] || fail "opérateur toujours disponible sans accès à l'API server"
echo "indisponible, comme attendu"
kubectl -n informer-operator patch networkpolicy informer-operator --type json \
  -p "[{\"op\":\"replace\",\"path\":\"/spec/egress/0/to/0/ipBlock/cidr\",\"value\":\"$good\"}]" >/dev/null
kubectl -n informer-operator rollout status deploy/informer-operator --timeout=120s >/dev/null
echo "de nouveau disponible une fois la règle corrigée"

step "SUCCÈS"
