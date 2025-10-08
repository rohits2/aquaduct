package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AquaductTunnelSpec defines the desired state of AquaductTunnel
type AquaductTunnelSpec struct {
	// BastionNames specifies which AquaductBastion resources the tunnel deployments should connect to for load balancing.
	// If empty, the tunnel will be deployed to all AquaductBastions.
	BastionNames []string `json:"bastionNames,omitempty"`
	Src          string   `json:"src"`
	Dst          string   `json:"dst"`
}

// AquaductTunnelStatus defines the observed state of AquaductTunnel
type AquaductTunnelStatus struct {
	DeploymentStatus string `json:"deploymentStatus,omitempty"`
	// CertificateStatus indicates the status of certificates required for the tunnel.
	// It might prompt the user to create an AquaductDomain if certificates are missing.
	CertificateStatus string `json:"certificateStatus,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status

// AquaductTunnel is the Schema for the aquaducttunnels API
type AquaductTunnel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AquaductTunnelSpec   `json:"spec,omitempty"`
	Status AquaductTunnelStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// AquaductTunnelList contains a list of AquaductTunnel
type AquaductTunnelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AquaductTunnel `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AquaductTunnel{}, &AquaductTunnelList{})
}
