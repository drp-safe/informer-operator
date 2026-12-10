// Package v1alpha1 contient l'API informer.drp-safe.com/v1alpha1.
//
// +kubebuilder:object:generate=true
// +groupName=informer.drp-safe.com
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	GroupVersion  = schema.GroupVersion{Group: "informer.drp-safe.com", Version: "v1alpha1"}
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}
	AddToScheme   = SchemeBuilder.AddToScheme
)

func init() {
	SchemeBuilder.Register(&InformerConfig{}, &InformerConfigList{}, &Informer{}, &InformerList{})
}

// SecretKeyRef désigne une clé d'un Secret du namespace de l'opérateur.
type SecretKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:default=REPORT_TOKEN
	// +optional
	Key string `json:"key,omitempty"`
}

// InClusterDestination : l'API destinataire est un service du cluster. La
// NetworkPolicy vise ses pods, sur le port du CONTENEUR (pas celui du Service :
// la règle s'évalue après la traduction d'adresse).
type InClusterDestination struct {
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`
	// +kubebuilder:validation:MinProperties=1
	PodSelector map[string]string `json:"podSelector"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`
}

// ExternalDestination : l'API destinataire est hors du cluster.
//
// Piège : si le nom de l'API résout vers une IP de NŒUD de ce cluster (service
// du cluster joint par son nom public), Envoy redirige le hostPort 443 vers
// 10443 AVANT l'évaluation de la règle. Il faut alors les IP des nœuds et le
// port 10443, sinon la règle ne correspond à rien, sans erreur. Préférer
// inCluster pour une API du cluster.
type ExternalDestination struct {
	// Blocs d'adresses autorisés, ex. 203.0.113.10/32.
	// +kubebuilder:validation:MinItems=1
	CIDRs []string `json:"cidrs"`
	// +kubebuilder:default=443
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`
}

// Destination : flux de sortie ouvert vers l'API destinataire. Exactement un
// des deux champs.
// +kubebuilder:validation:XValidation:rule="has(self.inCluster) != has(self.external)",message="renseigner exactement un de inCluster ou external"
type Destination struct {
	// +optional
	InCluster *InClusterDestination `json:"inCluster,omitempty"`
	// +optional
	External *ExternalDestination `json:"external,omitempty"`
}

// InformerConfigSpec : réglages communs à tous les Informer qui la référencent.
// Modifier version, reportBaseURL ou reportPath ici met à jour tous ces Informer.
type InformerConfigSpec struct {
	// Image d'informer, sans tag.
	// +kubebuilder:default="ghcr.io/drp-safe/informer"
	// +optional
	Image string `json:"image,omitempty"`
	// Version (tag d'image) d'informer déployée par défaut, ex. 1.1.0.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`
	Version string `json:"version"`
	// URL de base du POST (schéma et hôte), ex. https://app.example.com.
	// L'URL envoyée est reportBaseURL + reportPath + ?reportParams de l'Informer.
	// +kubebuilder:validation:Pattern=`^https?://[^/?#\s]+`
	ReportBaseURL string `json:"reportBaseURL"`
	// Chemin commun ajouté à reportBaseURL, ex. /api/webhooks/image-inventory.
	// Un Informer peut le remplacer par son propre reportPath.
	// +optional
	ReportPath string `json:"reportPath,omitempty"`
	// Autorise une URL en http:// (appel interne au cluster, en clair).
	// +optional
	AllowInsecure bool `json:"allowInsecure,omitempty"`
	// Jeton Bearer, lu dans un Secret du namespace de l'opérateur et recopié
	// dans le namespace de chaque Informer.
	TokenSecretRef SecretKeyRef `json:"tokenSecretRef"`
	// Planification par défaut des CronJobs, au format cron standard à 5
	// champs (minute heure jour mois jour-de-semaine), ex. "15 4 * * *" pour
	// chaque jour à 4 h 15, ou "@daily", "@every 6h".
	// +kubebuilder:default="15 4 * * *"
	// +optional
	Schedule string `json:"schedule,omitempty"`
	// Fuseau horaire de la planification (base IANA).
	// +kubebuilder:default="Europe/Paris"
	// +optional
	TimeZone string `json:"timeZone,omitempty"`
	// Labels ajoutés aux pods informer, ex. ceux qu'exige la règle d'entrée de
	// l'API destinataire. app=informer est toujours posé.
	// +optional
	PodLabels map[string]string `json:"podLabels,omitempty"`
	// Flux de sortie vers l'API destinataire.
	Destination Destination `json:"destination"`
}

// InformerConfigStatus : état observé.
type InformerConfigStatus struct {
	// Informer qui référencent cette configuration.
	// +optional
	Informers int32 `json:"informers,omitempty"`
	// IP:port de l'API server autorisés par les NetworkPolicy, relevés dans
	// l'EndpointSlice du service default/kubernetes.
	// +optional
	APIServerEndpoints []string `json:"apiServerEndpoints,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// InformerConfig : configuration commune (version, URL de base, jeton, réseau).
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=infcfg
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.spec.version`
// +kubebuilder:printcolumn:name="Base URL",type=string,JSONPath=`.spec.reportBaseURL`
// +kubebuilder:printcolumn:name="Path",type=string,JSONPath=`.spec.reportPath`
// +kubebuilder:printcolumn:name="Informers",type=integer,JSONPath=`.status.informers`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
type InformerConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InformerConfigSpec   `json:"spec"`
	Status InformerConfigStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type InformerConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InformerConfig `json:"items"`
}

// ImageFilter : filtrage du listing. Noms d'images sans tag ; une image dans
// les deux listes est refusée.
type ImageFilter struct {
	// Images jamais remontées.
	// +optional
	Exclude []string `json:"exclude,omitempty"`
	// Si non vide, seules ces images sont remontées.
	// +optional
	Include []string `json:"include,omitempty"`
}

// InformerSpec : un inventaire du namespace de la ressource.
type InformerSpec struct {
	// InformerConfig utilisée.
	// +kubebuilder:default=default
	// +optional
	ConfigRef string `json:"configRef,omitempty"`
	// Paramètres de query propres à cet Informer, ex. system_id: <uuid>.
	// Encodés par l'opérateur et ajoutés au chemin de la configuration.
	// +kubebuilder:validation:MaxProperties=20
	// +kubebuilder:validation:XValidation:rule="self.all(k, size(k) > 0)",message="clé de paramètre vide"
	// +optional
	ReportParams map[string]string `json:"reportParams,omitempty"`
	// Chemin imposé à cet Informer, à la place du reportPath de la
	// configuration ; query permise (forme 1.0.0 :
	// /api/webhooks/image-inventory?system_id=…). Une clé présente à la fois
	// dans cette query et dans reportParams est refusée.
	// +optional
	ReportPath string `json:"reportPath,omitempty"`
	// Version imposée à cet Informer, à la place de celle de la configuration.
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`
	// +optional
	Version string `json:"version,omitempty"`
	// Planification imposée à cet Informer, même format que celle de la
	// configuration.
	// +optional
	Schedule string `json:"schedule,omitempty"`
	// Fuseau horaire imposé à cet Informer.
	// +optional
	TimeZone string `json:"timeZone,omitempty"`
	// +optional
	Images ImageFilter `json:"images,omitempty"`
	// Suspend le CronJob sans le supprimer.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// InformerStatus : état observé.
type InformerStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Version effectivement déployée.
	// +optional
	Version string `json:"version,omitempty"`
	// URL complète du POST.
	// +optional
	ReportURL string `json:"reportURL,omitempty"`
	// Planification effective, fuseau compris.
	// +optional
	Schedule string `json:"schedule,omitempty"`
	// +optional
	LastScheduleTime *metav1.Time `json:"lastScheduleTime,omitempty"`
	// +optional
	LastSuccessfulTime *metav1.Time `json:"lastSuccessfulTime,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Informer : inventaire planifié des images de son namespace. L'opérateur y
// crée CronJob, NetworkPolicy, ConfigMap, Secret, ServiceAccount, Role et
// RoleBinding ; les supprimer revient à supprimer l'Informer.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=inf
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Config",type=string,JSONPath=`.spec.configRef`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.version`
// +kubebuilder:printcolumn:name="Schedule",type=string,JSONPath=`.status.schedule`
// +kubebuilder:printcolumn:name="Last run",type=string,JSONPath=`.status.conditions[?(@.type=="LastRun")].reason`
// +kubebuilder:printcolumn:name="Last success",type=date,JSONPath=`.status.lastSuccessfulTime`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.reportURL`,priority=1
type Informer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InformerSpec   `json:"spec"`
	Status InformerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type InformerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Informer `json:"items"`
}
