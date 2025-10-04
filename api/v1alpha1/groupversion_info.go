package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
	schema "k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

// +kubebuilder:object:generate=true
// +groupName=aquaduct.dev

//go:generate controller-gen object paths=./...

// GroupVersion is the group version used to register these objects.
var GroupVersion = metav1.GroupVersion{Group: "aquaduct.dev", Version: "v1alpha1"}

// SchemeBuilder is used to add go types to the GroupVersionKind scheme
// and to register the GroupVersion in the Scheme.
var SchemeBuilder = &scheme.Builder{GroupVersion: schema.GroupVersion(GroupVersion)}

// AddToScheme adds the types in this group-version to the given scheme.
func AddToScheme(s *runtime.Scheme) error {
	return SchemeBuilder.AddToScheme(s)
}
