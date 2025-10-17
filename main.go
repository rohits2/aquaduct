package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strings"

	aquaductv1alpha1 "aquaduct.dev/aquaduct/api/v1alpha1"
	cmd_package "aquaduct.dev/aquaduct/cmd"
	ddns "aquaduct.dev/aquaduct/ddns"
	frp "aquaduct.dev/aquaduct/frp"
	probe "aquaduct.dev/aquaduct/probe"
	"github.com/spf13/cobra"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

var rootCmd = &cobra.Command{
	Use:   "aquaduct",
	Short: "Aquaduct is a secure tunnel for local development",
	Long: `Aquaduct is a command-line interface that helps you manage secure tunnels
for your local development environment using frp.`,
	Run: func(cmd *cobra.Command, args []string) {
		cmd.Help()
	},
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

var hostCmd = &cobra.Command{
	Use:   "host",
	Short: "Host a proxy endpoint",
	Long:  `Host a proxy endpoint using frps.`,
	Run: func(cmd *cobra.Command, args []string) {
		controlPort, _ := cmd.Flags().GetInt("control-port")
		httpPort, _ := cmd.Flags().GetInt("http-port")
		httpsPort, _ := cmd.Flags().GetInt("https-port")
		token, _ := cmd.Flags().GetString("token")

		fmt.Printf("Hosting proxy endpoint with control-port: %d, http-port: %d, https-port: %d, token: %s\n", controlPort, httpPort, httpsPort, token)
		err := frp.FRPS(context.Background(), token, controlPort, httpPort, httpsPort)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error starting frps: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("frps started successfully.")
	},
}

var tunnelCmd = &cobra.Command{
	Use:   "tunnel [local-url] [remote-url]",
	Short: "Forward traffic using a proxy endpoint",
	Long:  `Forward traffic using the proxy endpoint from a remote URL to a local URL.`,
	Args:  cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		token, _ := cmd.Flags().GetString("token")
		host, _ := cmd.Flags().GetString("host")
		certPath, _ := cmd.Flags().GetString("cert-path")
		keyPath, _ := cmd.Flags().GetString("key-path")
		localURL := args[0]
		remoteURL := args[1]

		if strings.HasPrefix(remoteURL, "https://") {
			if certPath == "" {
				fmt.Fprintf(os.Stderr, "Error: --cert-path is required for HTTPS tunnels\n")
				os.Exit(1)
			}
			if keyPath == "" {
				fmt.Fprintf(os.Stderr, "Error: --key-path is required for HTTPS tunnels\n")
				os.Exit(1)
			}
		}

		fmt.Printf("Forwarding traffic with token: %s, host: %s, from %s to %s\n", token, host, remoteURL, localURL)
		err := frp.FRPC(context.Background(), token, host, localURL, remoteURL, certPath, keyPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error starting frpc: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("frpc started successfully.")
	},
}

var ddnsCmd = &cobra.Command{
	Use:   "ddns",
	Short: "Manage DNS records",
	Long:  `Manage DNS records using the CloudFlare API.`,
}

var ddnsListCmd = &cobra.Command{
	Use:   "list [domain]",
	Short: "List all DNS records for a domain",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		domain := args[0]
		apiToken, _ := cmd.Flags().GetString("token")

		client, err := ddns.NewDDNSClient(context.Background(), apiToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating DDNS client: %v\n", err)
			os.Exit(1)
		}

		records, err := client.ListRecords(domain)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing DNS records: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("DNS Records for %s:\n", domain)
		for _, r := range records {
			fmt.Printf("  ID: %s, Type: %s, Name: %s, Content: %s, Proxied: %t\n", r.ID, r.Type, r.Name, r.Content, *r.Proxied)
		}
	},
}

var ddnsAddCmd = &cobra.Command{
	Use:   "add [domain] [ip-address]",
	Short: "Add a new A record for a domain",
	Args:  cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		domain := args[0]
		ipAddress := args[1]
		apiToken, _ := cmd.Flags().GetString("token")

		client, err := ddns.NewDDNSClient(context.Background(), apiToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating DDNS client: %v\n", err)
			os.Exit(1)
		}

		err = client.AddRecord(domain, ipAddress)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error adding DNS record: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Successfully added DNS record: %s -> %s\n", domain, ipAddress)
	},
}

var ddnsRemoveCmd = &cobra.Command{
	Use:   "remove [domain] [ip-address]",
	Short: "Remove an A record for a domain",
	Args:  cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		domain := args[0]
		ipAddress := args[1]
		apiToken, _ := cmd.Flags().GetString("token")

		client, err := ddns.NewDDNSClient(context.Background(), apiToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating DDNS client: %v\n", err)
			os.Exit(1)
		}

		err = client.RemoveRecord(domain, ipAddress)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error removing DNS record: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Successfully removed DNS record: %s -> %s\n", domain, ipAddress)
	},
}

var ddnsSyncCmd = &cobra.Command{
	Use:   "sync [domain] [ip-addresses...]",
	Short: "Sync A records for a domain to exact IP addresses",
	Args:  cobra.MinimumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		domain := args[0]
		ipAddresses := args[1:]
		apiToken, _ := cmd.Flags().GetString("token")

		client, err := ddns.NewDDNSClient(context.Background(), apiToken)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error creating DDNS client: %v\n", err)
			os.Exit(1)
		}

		err = client.SyncRecords(domain, ipAddresses)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error syncing DNS records: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Successfully synced DNS records for %s.\n", domain)
	},
}

var probeCmd = &cobra.Command{
	Use:   "probe",
	Short: "Determine if this node has a public IPv4 address",
	Long:  `Determine if this node has a public IPv4 address, and optionally create an AquaductBastion.`,
	Run: func(cmd *cobra.Command, args []string) {
		probePort, _ := cmd.Flags().GetInt("port")

		// Get public IP first
		publicIP, err := probe.GetPublicIP()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting public IP: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Detected public IP: %s\n", publicIP)

		// Create mux and add public IP endpoint
		mux := http.NewServeMux()
		mux.HandleFunc("/public-ip", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, publicIP)
		})

		// Start the web server
		actualPort, serverURL, err := probe.StartWebServer(probePort, mux)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error starting probe web server: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Probe web server started on %s (port %d)\n", serverURL, actualPort)

		// Check accessibility
		publicServerURL := fmt.Sprintf("http://%s:%d", publicIP, actualPort)
		fmt.Printf("Checking accessibility of %s from public internet...\n", publicServerURL)
		isAccessible, err := probe.CheckAccessibility(publicServerURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error checking accessibility: %v\n", err)
			// Don't exit, just report the error
		}

		if isAccessible {
			fmt.Printf("Successfully accessed probe server at %s\n", publicServerURL)
			if createHostName != "" {
				createAquaductBastion(publicIP)
			}
		} else {
			fmt.Printf("Could not access probe server at %s. It might be behind a NAT or firewall.\n", publicServerURL)
		}

	},
}

func generateRandomToken() string {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		panic(err) // Should not happen
	}
	return hex.EncodeToString(bytes)
}

func createAquaductBastion(publicIP string) {
	fmt.Printf("Create host with name: %s\n", createHostName)

	// Get current namespace
	namespace := "default" // fallback
	if data, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace"); err == nil {
		namespace = strings.TrimSpace(string(data))
	}

	// Set up scheme for Kubernetes client
	scheme := runtime.NewScheme()
	if err := aquaductv1alpha1.AddToScheme(scheme); err != nil {
		fmt.Fprintf(os.Stderr, "Error adding AquaductBastion to scheme: %v\n", err)
		os.Exit(1)
	}

	// Get Kubernetes config
	cfg, err := config.GetConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting Kubernetes config: %v\n", err)
		os.Exit(1)
	}

	// Create Kubernetes client
	cl, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error creating Kubernetes client: %v\n", err)
		os.Exit(1)
	}

	// Check if AquaductBastion already exists
	existingBastion := &aquaductv1alpha1.AquaductBastion{}
	err = cl.Get(context.TODO(), client.ObjectKey{Name: createHostName, Namespace: namespace}, existingBastion)
	if err != nil && !k8serrors.IsNotFound(err) {
		fmt.Fprintf(os.Stderr, "Error checking existing AquaductBastion: %v\n", err)
		os.Exit(1)
	}

	if k8serrors.IsNotFound(err) {
		// Create new AquaductBastion
		bastion := &aquaductv1alpha1.AquaductBastion{
			ObjectMeta: metav1.ObjectMeta{
				Name:      createHostName,
				Namespace: namespace,
			},
			Spec: aquaductv1alpha1.AquaductBastionSpec{
				PublicIP: publicIP,
				Token:    generateRandomToken(),
			},
		}

		// Create the AquaductBastion in the cluster
		if err := cl.Create(context.TODO(), bastion); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating AquaductBastion: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Successfully created AquaductBastion '%s' with public IP %s\n", createHostName, publicIP)
	} else {
		// Update existing AquaductBastion
		existingBastion.Spec.PublicIP = publicIP
		// Keep existing token, don't regenerate
		if err := cl.Update(context.TODO(), existingBastion); err != nil {
			fmt.Fprintf(os.Stderr, "Error updating AquaductBastion: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Successfully updated AquaductBastion '%s' with public IP %s\n", createHostName, publicIP)
	}
}

var operatorCmd = &cobra.Command{
	Use:   "operator",
	Short: "Run the Aquaduct Operator",
	Long:  `Run the Aquaduct Operator to manage Kubernetes homelab exposure.`,
	Run: func(cmd *cobra.Command, args []string) {
		cmd_package.RunOperator()
	},
}

func init() {
	// Host Command Flags and Addition
	hostCmd.Flags().IntP("control-port", "c", 9092, "Control port for frps")
	hostCmd.Flags().IntP("http-port", "H", 80, "HTTP port for frps")
	hostCmd.Flags().IntP("https-port", "S", 443, "HTTPS port for frps")
	hostCmd.Flags().StringP("token", "t", "", "Auth token for frps")
	hostCmd.MarkFlagRequired("token")
	rootCmd.AddCommand(hostCmd)

	// Tunnel Command Flags and Addition
	tunnelCmd.Flags().StringP("token", "t", "", "Auth token for frpc")
	tunnelCmd.Flags().StringP("host", "H", "", "FRP server host (e.g., frp://aquaduct.dev:9092)")
	tunnelCmd.Flags().StringP("cert-path", "C", "", "Path to the TLS certificate file (required for HTTPS tunnels)")
	tunnelCmd.Flags().StringP("key-path", "K", "", "Path to the TLS key file (required for HTTPS tunnels)")
	tunnelCmd.MarkFlagRequired("token")
	tunnelCmd.MarkFlagRequired("host")
	rootCmd.AddCommand(tunnelCmd)

	// DDNS Command and Subcommands Addition
	ddnsCmd.PersistentFlags().StringP("token", "t", os.Getenv("CLOUDFLARE_API_TOKEN"), "Cloudflare API token (or set CLOUDFLARE_API_TOKEN env var)")
	rootCmd.AddCommand(ddnsCmd)
	ddnsCmd.AddCommand(ddnsListCmd)
	ddnsCmd.AddCommand(ddnsAddCmd)
	ddnsCmd.AddCommand(ddnsRemoveCmd)
	ddnsCmd.AddCommand(ddnsSyncCmd)

	probeCmd.Flags().StringVarP(&createHostName, "create-host", "", "", "Create an AquaductBastion if a public IPv4 is found. Optionally specify a name.")
	probeCmd.Flags().IntP("port", "p", 0, "Port for the probe web server (0 for random)")
	rootCmd.AddCommand(probeCmd)

	// Operator Command Addition
	rootCmd.AddCommand(operatorCmd)
}

var createHostName string

func main() {
	Execute()
}
