load("@rules_go//go:def.bzl", "go_binary", "go_library", "go_test")

# Util library
go_library(
    name = "util",
    srcs = ["util.go"],
    visibility = ["//visibility:public"],
)

go_test(
    name = "util_test",
    srcs = ["util_test.go"],
    deps = [":util"],
)

# Auth library
go_library(
    name = "auth",
    srcs = ["auth.go"],
    visibility = ["//visibility:public"],
    deps = [
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/apis/meta/v1/unstructured",
        "@io_k8s_client_go//kubernetes",
        "@io_k8s_client_go//rest",
        "@io_k8s_client_go//tools/clientcmd",
        "@io_k8s_sigs_controller_runtime//pkg/client",
    ],
)

go_test(
    name = "auth_test",
    srcs = ["auth_test.go"],
    deps = [":auth"],
)

# CF DDNS library
go_library(
    name = "cf_ddns",
    srcs = ["cf_ddns.go"],
    visibility = ["//visibility:public"],
    deps = [
        ":auth",
        ":util",
    ],
)

go_test(
    name = "cf_ddns_test",
    srcs = ["cf_ddns_test.go"],
    deps = [":cf_ddns"],
)

# CF Cert library
go_library(
    name = "cf_cert",
    srcs = ["cf_cert.go"],
    visibility = ["//visibility:public"],
    deps = [
        ":auth",
        ":util",
        "@com_github_cert_manager_cert_manager//pkg/apis/certmanager/v1:certmanager",
        "@com_github_cert_manager_cert_manager//pkg/apis/meta/v1:meta",
        "@com_github_cert_manager_cert_manager//pkg/client/clientset/versioned",
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/apis/meta/v1/unstructured",
        "@io_k8s_apimachinery//pkg/runtime/schema",
        "@io_k8s_client_go//kubernetes",
        "@io_k8s_client_go//rest",
        "@io_k8s_client_go//tools/clientcmd",
        "@io_k8s_sigs_controller_runtime//pkg/client",
    ],
)

go_test(
    name = "cf_cert_test",
    srcs = ["cf_cert_test.go"],
    deps = [":cf_cert"],
)

# FRP library
go_library(
    name = "frp",
    srcs = ["frp.go"],
    data = ["//factoros/aquaduct/frp_bin"],
    
    visibility = ["//visibility:public"],
    deps = [":util"],
)

go_test(
    name = "frp_test",
    srcs = ["frp_test.go"],
    deps = [
        ":frp",
        "@com_github_onsi_ginkgo_v2//:ginkgo",
        "@com_github_onsi_gomega//:gomega",
        "@rules_go//go/tools/bazel",
    ],
)

# K8s Operator library
go_library(
    name = "k8s_operator",
    srcs = ["k8s_operator.go"],
    visibility = ["//visibility:public"],
    deps = [
        ":auth",
        ":cf_cert",
        ":util",
        "//factoros/aquaduct-go/api/v1:api",
        "@com_github_cert_manager_cert_manager//pkg/apis/acme/v1:acme",
        "@com_github_cert_manager_cert_manager//pkg/apis/certmanager/v1:certmanager",
        "@com_github_cert_manager_cert_manager//pkg/apis/meta/v1:meta",
        "@com_github_cert_manager_cert_manager//pkg/client/clientset/versioned",
        "@io_k8s_api//apps/v1:apps",
        "@io_k8s_api//batch/v1:batch",
        "@io_k8s_api//core/v1:core",
        "@io_k8s_apimachinery//pkg/api/errors",
        "@io_k8s_apimachinery//pkg/api/resource",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/apis/meta/v1/unstructured",
        "@io_k8s_apimachinery//pkg/runtime",
        "@io_k8s_apimachinery//pkg/runtime/schema",
        "@io_k8s_apimachinery//pkg/runtime/serializer",
        "@io_k8s_client_go//kubernetes",
        "@io_k8s_client_go//rest",
        "@io_k8s_client_go//tools/clientcmd",
        "@io_k8s_sigs_controller_runtime//:controller-runtime",
        "@io_k8s_sigs_controller_runtime//pkg/client",
        "@io_k8s_sigs_controller_runtime//pkg/client/config",
        "@io_k8s_sigs_controller_runtime//pkg/controller",
        "@io_k8s_sigs_controller_runtime//pkg/handler",
        "@io_k8s_sigs_controller_runtime//pkg/manager",
        "@io_k8s_sigs_controller_runtime//pkg/reconcile",
        "@io_k8s_sigs_controller_runtime//pkg/source",
    ],
)

go_test(
    name = "k8s_operator_test",
    timeout = "short",
    srcs = ["k8s_operator_test.go"],
    env = {
        "KUBEBUILDER_ASSETS": "/home/rohit/.local/share/kubebuilder-envtest/k8s/1.34.1-linux-amd64",
    },
    data = [
        "//factoros/aquaduct-go/k8s:templates/crds.yaml",
    ],
    deps = [
        ":k8s_operator",
        "@com_github_cert_manager_cert_manager//pkg/client/clientset/versioned",
        "@com_github_onsi_ginkgo_v2//:ginkgo",
        "@com_github_onsi_gomega//:gomega",
        "@io_k8s_api//apps/v1:apps",
        "@io_k8s_api//batch/v1:batch",
        "@io_k8s_api//core/v1:core",
        "@com_github_cert_manager_cert_manager//pkg/apis/certmanager/v1:certmanager",
        "@io_k8s_apimachinery//pkg/apis/meta/v1:meta",
        "@io_k8s_apimachinery//pkg/apis/meta/v1/unstructured",
        "@io_k8s_apimachinery//pkg/runtime/schema",
        "@io_k8s_client_go//rest",
        "@io_k8s_sigs_controller_runtime//pkg/client",
        "@io_k8s_sigs_controller_runtime//pkg/envtest",
    ],
)

# Main aquaduct library
go_library(
    name = "aquaduct",
    srcs = ["aquaduct.go"],
    visibility = ["//visibility:public"],
    deps = [
        ":auth",
        ":cf_cert",
        ":cf_ddns",
        ":frp",
        ":k8s_operator",
        ":util",
        "@io_k8s_client_go//tools/clientcmd",
    ],
)
 

go_test(
    name = "aquaduct_test",
    srcs = ["aquaduct_test.go"],
    deps = [
        ":aquaduct",
        "@com_github_urfave_cli_v2//:cli",
    ],
)

# Main binary
go_binary(
    name = "aquaduct_go",
    srcs = ["main.go"],
    visibility = ["//visibility:public"],
    deps = [
        ":aquaduct",
        "@com_github_urfave_cli_v2//:cli",
    ],
)
