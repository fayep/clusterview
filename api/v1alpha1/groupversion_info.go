// Package v1alpha1 contains the API types for the clusterview.example.com group.
// +kubebuilder:object:generate=true
// +groupName=clusterview.example.com
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is the group/version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "clusterview.example.com", Version: "v1alpha1"}

	// SchemeBuilder registers the types in this group-version.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &ClusterView{}, &ClusterViewList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
