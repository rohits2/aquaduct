package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AquaductDomainSpec defines the desired state of AquaductDomain
type AquaductDomainSpec struct {
	// Domain is the domain name to be managed by Aquaduct.
	Domain string `json:"domain"`

	// PublicIP is the public IPv4 address that the domain should resolve to.
	AquaductBastions []string `json:"aquaductBastions"`
}

// AquaductDomainStatus defines the observed state of AquaductDomain
type AquaductDomainStatus struct {
	// ResolvedIP is the IP address that the domain currently resolves to.
	ResolvedIPs []string `json:"resolvedIP,omitempty"`

	// LastCronJobFailure is the time of the last failed DNS update CronJob.
	LastCronJobFailure *metav1.Time `json:"lastCronJobFailure,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// AquaductDomain is the Schema for the aquaductdomains API
type AquaductDomain struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AquaductDomainSpec   `json:"spec,omitempty"`
	Status AquaductDomainStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// AquaductDomainList contains a list of AquaductDomain
type AquaductDomainList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AquaductDomain `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AquaductDomain{}, &AquaductDomainList{})
}
