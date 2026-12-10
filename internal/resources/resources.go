// Package resources construit, sans accès au cluster, les objets qu'un
// Informer fait exister dans son namespace.
package resources

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	batchac "k8s.io/client-go/applyconfigurations/batch/v1"
	coreac "k8s.io/client-go/applyconfigurations/core/v1"
	metaac "k8s.io/client-go/applyconfigurations/meta/v1"
	netac "k8s.io/client-go/applyconfigurations/networking/v1"
	rbacac "k8s.io/client-go/applyconfigurations/rbac/v1"
	"sigs.k8s.io/yaml"

	"github.com/drp-safe/informer-operator/api/v1alpha1"
	"github.com/drp-safe/informer-operator/internal/imagename"
)

const (
	// ManagedByLabel marque tout objet créé par l'opérateur ; le cache de
	// l'opérateur ne voit que ceux-là.
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedByValue = "informer-operator"
	// InstanceLabel : nom de l'Informer propriétaire.
	InstanceLabel = "app.kubernetes.io/instance"

	tokenKey   = "REPORT_TOKEN"
	configDir  = "/etc/informer"
	configFile = "config.yaml"
)

// Endpoint : une adresse de l'API server, après traduction d'adresse.
type Endpoint struct {
	Addr netip.Addr
	Port int32
}

func (e Endpoint) String() string { return netip.AddrPortFrom(e.Addr, uint16(e.Port)).String() }

// Input : ce dont dépend l'état désiré d'un Informer.
type Input struct {
	Informer  *v1alpha1.Informer
	Config    *v1alpha1.InformerConfig
	Token     []byte
	APIServer []Endpoint
}

// Desired : objets à appliquer, et valeurs reportées dans le statut.
type Desired struct {
	Version   string
	ReportURL string
	// Schedule : planification effective, fuseau compris, pour le statut.
	Schedule string

	ServiceAccount *coreac.ServiceAccountApplyConfiguration
	Role           *rbacac.RoleApplyConfiguration
	RoleBinding    *rbacac.RoleBindingApplyConfiguration
	Secret         *coreac.SecretApplyConfiguration
	ConfigMap      *coreac.ConfigMapApplyConfiguration
	NetworkPolicy  *netac.NetworkPolicyApplyConfiguration
	CronJob        *batchac.CronJobApplyConfiguration
}

// Noms des objets d'un Informer, tous dérivés du sien.
func ServiceAccountName(inf string) string { return inf }
func RoleName(inf string) string           { return inf + "-pod-lister" }
func SecretName(inf string) string         { return inf + "-token" }
func ConfigMapName(inf string) string      { return inf + "-settings" }
func NetworkPolicyName(inf string) string  { return inf }
func CronJobName(inf string) string        { return inf }

// InvalidSpecError : erreur de configuration, à corriger par l'utilisateur
// (pas une panne passagère à réessayer).
type InvalidSpecError struct{ Err error }

func (e InvalidSpecError) Error() string { return e.Err.Error() }
func (e InvalidSpecError) Unwrap() error { return e.Err }

// fileConfig : contenu de /etc/informer/config.yaml (format d'informer ≥ 1.1.0).
type fileConfig struct {
	Report struct {
		BaseURL string `json:"base_url"`
		Path    string `json:"path"`
	} `json:"report"`
	Images struct {
		Exclude []string `json:"exclude"`
		Include []string `json:"include"`
	} `json:"images"`
}

// Build calcule l'état désiré. Une erreur InvalidSpecError signale une
// configuration à corriger ; rien ne doit alors être appliqué.
func Build(in Input) (*Desired, error) {
	inf, cfg := in.Informer, in.Config
	name, ns := inf.Name, inf.Namespace

	if err := imagename.CheckLists(inf.Spec.Images.Include, inf.Spec.Images.Exclude); err != nil {
		return nil, InvalidSpecError{err}
	}
	suffix, err := imagename.ReportSuffix(cfg.Spec.ReportPath, inf.Spec.ReportPath, inf.Spec.ReportParams)
	if err != nil {
		return nil, InvalidSpecError{err}
	}
	reportURL, err := imagename.JoinURL(cfg.Spec.ReportBaseURL, suffix)
	if err != nil {
		return nil, InvalidSpecError{err}
	}
	if len(in.APIServer) == 0 {
		// Sans ces adresses, la NetworkPolicy bloquerait l'API server et le
		// Job échouerait en silence ; on n'ouvre pas tout pour autant.
		return nil, fmt.Errorf("adresses de l'API server inconnues (EndpointSlice default/kubernetes)")
	}

	version := cfg.Spec.Version
	if inf.Spec.Version != "" {
		version = inf.Spec.Version
	}
	schedule := cfg.Spec.Schedule
	if inf.Spec.Schedule != "" {
		schedule = inf.Spec.Schedule
	}
	timeZone := cfg.Spec.TimeZone
	if inf.Spec.TimeZone != "" {
		timeZone = inf.Spec.TimeZone
	}
	if err := checkSchedule(schedule, timeZone); err != nil {
		return nil, InvalidSpecError{err}
	}

	var fc fileConfig
	fc.Report.BaseURL = cfg.Spec.ReportBaseURL
	fc.Report.Path = suffix
	fc.Images.Exclude = nonNil(inf.Spec.Images.Exclude)
	fc.Images.Include = nonNil(inf.Spec.Images.Include)
	configYAML, err := yaml.Marshal(fc)
	if err != nil {
		return nil, err
	}

	labels := map[string]string{
		"app.kubernetes.io/name": "informer",
		InstanceLabel:            name,
		ManagedByLabel:           ManagedByValue,
	}
	owner := metaac.OwnerReference().
		WithAPIVersion(v1alpha1.GroupVersion.String()).
		WithKind("Informer").
		WithName(name).
		WithUID(inf.UID).
		WithController(true).
		WithBlockOwnerDeletion(true)

	podLabels := map[string]string{}
	for k, v := range cfg.Spec.PodLabels {
		podLabels[k] = v
	}
	for k, v := range labels {
		podLabels[k] = v
	}
	podLabels["app"] = "informer"

	d := &Desired{Version: version, ReportURL: reportURL, Schedule: schedule}
	if timeZone != "" {
		d.Schedule += " (" + timeZone + ")"
	}

	d.ServiceAccount = coreac.ServiceAccount(ServiceAccountName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner)

	d.Role = rbacac.Role(RoleName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).
		WithRules(rbacac.PolicyRule().WithAPIGroups("").WithResources("pods").WithVerbs("list"))

	d.RoleBinding = rbacac.RoleBinding(RoleName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).
		WithRoleRef(rbacac.RoleRef().WithAPIGroup("rbac.authorization.k8s.io").WithKind("Role").WithName(RoleName(name))).
		WithSubjects(rbacac.Subject().WithKind("ServiceAccount").WithName(ServiceAccountName(name)).WithNamespace(ns))

	d.Secret = coreac.Secret(SecretName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).
		WithType(corev1.SecretTypeOpaque).
		WithData(map[string][]byte{tokenKey: in.Token})

	d.ConfigMap = coreac.ConfigMap(ConfigMapName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).
		WithData(map[string]string{configFile: string(configYAML)})

	d.NetworkPolicy = networkPolicy(name, ns, labels, owner, cfg.Spec.Destination, in.APIServer)

	env := []*coreac.EnvVarApplyConfiguration{
		coreac.EnvVar().WithName("TARGET_NAMESPACE").WithValue(ns),
		coreac.EnvVar().WithName("CONFIG_FILE").WithValue(configDir + "/" + configFile),
		coreac.EnvVar().WithName(tokenKey).WithValueFrom(coreac.EnvVarSource().
			WithSecretKeyRef(coreac.SecretKeySelector().WithName(SecretName(name)).WithKey(tokenKey))),
	}
	if cfg.Spec.AllowInsecure {
		env = append(env, coreac.EnvVar().WithName("REPORT_ALLOW_INSECURE").WithValue("true"))
	}

	container := coreac.Container().
		WithName("informer").
		WithImage(cfg.Spec.Image + ":" + version).
		WithEnv(env...).
		WithVolumeMounts(coreac.VolumeMount().WithName("settings").WithMountPath(configDir).WithReadOnly(true)).
		WithSecurityContext(coreac.SecurityContext().
			WithAllowPrivilegeEscalation(false).
			WithReadOnlyRootFilesystem(true).
			WithCapabilities(coreac.Capabilities().WithDrop("ALL"))).
		WithResources(coreac.ResourceRequirements().
			WithRequests(corev1.ResourceList{corev1.ResourceCPU: mustQuantity("10m"), corev1.ResourceMemory: mustQuantity("32Mi")}).
			WithLimits(corev1.ResourceList{corev1.ResourceMemory: mustQuantity("128Mi")}))

	pod := coreac.PodTemplateSpec().
		WithLabels(podLabels).
		WithSpec(coreac.PodSpec().
			WithServiceAccountName(ServiceAccountName(name)).
			WithAutomountServiceAccountToken(true).
			WithRestartPolicy(corev1.RestartPolicyNever).
			WithSecurityContext(coreac.PodSecurityContext().
				WithRunAsNonRoot(true).WithRunAsUser(1001).WithRunAsGroup(1001).
				WithSeccompProfile(coreac.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault))).
			WithContainers(container).
			WithVolumes(coreac.Volume().WithName("settings").
				WithConfigMap(coreac.ConfigMapVolumeSource().WithName(ConfigMapName(name)))))

	cj := batchac.CronJobSpec().
		WithSchedule(schedule).
		WithConcurrencyPolicy(batchv1.ForbidConcurrent).
		WithSuspend(inf.Spec.Suspend).
		WithSuccessfulJobsHistoryLimit(1).
		WithFailedJobsHistoryLimit(3).
		WithJobTemplate(batchac.JobTemplateSpec().
			WithLabels(labels).
			WithSpec(batchac.JobSpec().
				WithBackoffLimit(2).
				WithActiveDeadlineSeconds(300).
				WithTTLSecondsAfterFinished(86400).
				WithTemplate(pod)))
	if timeZone != "" {
		cj = cj.WithTimeZone(timeZone)
	}
	d.CronJob = batchac.CronJob(CronJobName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).WithSpec(cj)

	return d, nil
}

// networkPolicy : aucune entrée ; en sortie, DNS, API server et destinataire.
func networkPolicy(name, ns string, labels map[string]string, owner *metaac.OwnerReferenceApplyConfiguration,
	dest v1alpha1.Destination, apiServer []Endpoint) *netac.NetworkPolicyApplyConfiguration {

	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(proto corev1.Protocol, p int32) *netac.NetworkPolicyPortApplyConfiguration {
		return netac.NetworkPolicyPort().WithProtocol(proto).WithPort(intstr.FromInt32(p))
	}

	dns := netac.NetworkPolicyEgressRule().
		WithTo(netac.NetworkPolicyPeer().
			WithNamespaceSelector(metaac.LabelSelector().WithMatchLabels(map[string]string{"kubernetes.io/metadata.name": "kube-system"})).
			WithPodSelector(metaac.LabelSelector().WithMatchLabels(map[string]string{"k8s-app": "kube-dns"}))).
		WithPorts(port(udp, 53), port(tcp, 53))

	// API server : la règle s'évalue après traduction d'adresse, donc sur les
	// endpoints réels (IP des nœuds du plan de contrôle, port 6443), pas sur la
	// ClusterIP du service kubernetes ni son port 443.
	api := netac.NetworkPolicyEgressRule()
	ports := map[int32]bool{}
	for _, e := range apiServer {
		api = api.WithTo(netac.NetworkPolicyPeer().WithIPBlock(netac.IPBlock().WithCIDR(hostCIDR(e.Addr))))
		ports[e.Port] = true
	}
	for _, p := range sortedPorts(ports) {
		api = api.WithPorts(port(tcp, p))
	}

	target := netac.NetworkPolicyEgressRule()
	switch {
	case dest.InCluster != nil:
		target = target.
			WithTo(netac.NetworkPolicyPeer().
				WithNamespaceSelector(metaac.LabelSelector().WithMatchLabels(map[string]string{"kubernetes.io/metadata.name": dest.InCluster.Namespace})).
				WithPodSelector(metaac.LabelSelector().WithMatchLabels(dest.InCluster.PodSelector))).
			WithPorts(port(tcp, dest.InCluster.Port))
	case dest.External != nil:
		for _, c := range dest.External.CIDRs {
			target = target.WithTo(netac.NetworkPolicyPeer().WithIPBlock(netac.IPBlock().WithCIDR(c)))
		}
		p := dest.External.Port
		if p == 0 {
			p = 443
		}
		target = target.WithPorts(port(tcp, p))
	}

	return netac.NetworkPolicy(NetworkPolicyName(name), ns).
		WithLabels(labels).WithOwnerReferences(owner).
		WithSpec(netac.NetworkPolicySpec().
			WithPodSelector(metaac.LabelSelector().WithMatchLabels(map[string]string{"app": "informer", InstanceLabel: name})).
			WithPolicyTypes(networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress).
			WithEgress(dns, api, target))
}

func hostCIDR(a netip.Addr) string {
	return netip.PrefixFrom(a, a.BitLen()).String()
}

func sortedPorts(m map[int32]bool) []int32 {
	out := make([]int32, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func mustQuantity(s string) resource.Quantity { return resource.MustParse(s) }

// checkSchedule applique les règles des CronJobs : format cron standard (même
// analyseur que Kubernetes), fuseau IANA connu, et pas de TZ= dans
// l'expression, que Kubernetes refuse quand timeZone est renseigné.
func checkSchedule(schedule, timeZone string) error {
	if strings.Contains(schedule, "TZ=") {
		return fmt.Errorf("planification %q : fuseau à donner dans timeZone, pas dans l'expression", schedule)
	}
	if _, err := cron.ParseStandard(schedule); err != nil {
		return fmt.Errorf("planification %q invalide : %v", schedule, err)
	}
	if timeZone != "" {
		if _, err := time.LoadLocation(timeZone); err != nil {
			return fmt.Errorf("fuseau horaire %q inconnu", timeZone)
		}
	}
	return nil
}
