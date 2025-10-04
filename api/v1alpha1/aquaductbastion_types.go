package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AquaductBastionSpec defines the desired state of AquaductBastion
type AquaductBastionSpec struct {
	// PublicIP is the public IPv4 address of the bastion host.
	PublicIP string `json:"publicIP"`
	Token    string `json:"token,omitempty"`
}

// AquaductBastionStatus defines the observed state of AquaductBastion
type AquaductBastionStatus struct {
	// DeploymentStatus reflects the status of the associated aquaduct host deployment.
	DeploymentStatus string `json:"deploymentStatus,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// AquaductBastion is the Schema for the aquaductbastions API
type AquaductBastion struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AquaductBastionSpec   `json:"spec,omitempty"`
	Status AquaductBastionStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// AquaductBastionList contains a list of AquaductBastion
type AquaductBastionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AquaductBastion `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AquaductBastion{}, &AquaductBastionList{})
}
