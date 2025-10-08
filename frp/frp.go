package frp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	syscall "syscall"
	"time"
)

// GenerateClientConfig generates the complete frpc.toml content
// GenerateClientConfig generates the complete frpc.toml content
func GenerateClientConfig(serverAddr string, serverPort int, authToken string, proxies []string) (string, error) {
	configContent := fmt.Sprintf(`serverAddr = "%s"
serverPort = %d
auth.token = "%s"
%s`, serverAddr, serverPort, authToken, strings.Join(proxies, "\n"))

	return configContent, nil
}

func firstExistingPath(paths ...string) (string, error) {
	fmt.Printf("firstExistingPath %d\n", len(paths))
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Printf("firstExistingPath cwd  err %s\n", err)
		return "", err
	}
	fmt.Printf("firstExistingPath cwd %s\n", cwd)
	for _, path := range paths {
		path = filepath.Join(cwd, path)
		if _, err := os.Stat(path); err == nil {
			fmt.Printf("Found existing path: %s\n", path)
			return path, nil
		}
		fmt.Printf("Not found existing path: %s\n", path)
	}
	return "", fmt.Errorf("no existing path found in %v", paths)
}

// getFRPSBinaryPath generates the path to the FRPS binary
func getFRPSBinaryPath() (string, error) {
	return firstExistingPath("../frp_bin/frps", "./frp_bin/frps")
}

// getFRPCBinaryPath generates the path to the FRPC binary
func getFRPCBinaryPath() (string, error) {
	return firstExistingPath("../frp_bin/frpc", "./frp_bin/frpc")
}

// isPortAvailable checks if a TCP port is available for binding
func isPortAvailable(port int) error {
	addr := fmt.Sprintf(":%d", port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	listener.Close()
	return nil
}

const (
	FRPS_TEMPLATE = `bindPort = %d
vhostHTTPPort = %d
vhostHTTPSPort = %d
auth.method = "token"
auth.token = "%s"`
	FRPC_TEMPLATE_BASIC = `
[[proxies]]
name = "%s"
type = "%s"
localIP = "%s"
localPort = %d
remotePort = %d`
	FRPC_TEMPLATE_HTTPS_TERMINATOR = `
[[proxies]]
name = "%s"
type = "https"
customDomains = ["%s"]

[proxies.plugin]
type = "https2http"
localAddr = "%s:%d"
crtPath = "%s"
keyPath = "%s"
requestHeaders.set.x-from-where = "frp"
requestHeaders.set.Access-Control-Allow-Origin = "*"`
	FRPC_TEMPLATE_HTTP_TERMINATOR = `
[[proxies]]
name = "%s"
type = "http"
customDomains = ["%s"]

[proxies.plugin]
type = "http2http"
localAddr = "%s:%d"
requestHeaders.set.x-from-where = "frp"
requestHeaders.set.Access-Control-Allow-Origin = "*"`
	FRPC_TEMPLATE_HTTPS_TUNNEL = `
[[proxies]]
name = "%s"
type = "https"
customDomains = ["%s"]

[proxies.plugin]
type = "https2https"
localAddr = "%s:%d"
crtPath = "%s"
keyPath = "%s"
requestHeaders.set.x-from-where = "frp"
requestHeaders.set.Access-Control-Allow-Origin = "*"`
)

// runAndWaitWithSignalForwarding starts the command with signal forwarding and waits for it
func runAndWaitWithSignalForwarding(ctx context.Context, cmd *exec.Cmd) error {
	// Handle SIGINT and forward to the process
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT)
	defer signal.Stop(sigChan)

	go func() {
		<-sigChan
		cmd.Process.Signal(syscall.SIGINT)
	}()

	// Wait for either the command to finish or context cancellation
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Context canceled, kill the process
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		return ctx.Err()
	}
}

// FRPS starts the FRP server
func FRPS(ctx context.Context, token string, controlPort int, httpVhostPort, httpsVhostPort int) error {
	fmt.Printf("FRPS: Starting with controlPort=%d, httpVhostPort=%d, httpsVhostPort=%d\n", controlPort, httpVhostPort, httpsVhostPort)
	binaryPath, err := getFRPSBinaryPath()
	if err != nil {
		fmt.Printf("FRPS: Error getting binary path: %v\n", err)
		return err
	}
	// Set defaults if not provided
	if httpVhostPort == 0 {
		httpVhostPort = 80
	}
	if httpsVhostPort == 0 {
		httpsVhostPort = 443
	}
	// Check if the ports are available
	if err := isPortAvailable(controlPort); err != nil {
		return fmt.Errorf("control port %d is not available: %v", controlPort, err)
	}
	if err := isPortAvailable(httpVhostPort); err != nil {
		return fmt.Errorf("HTTP vhost port %d is not available: %v", httpVhostPort, err)
	}
	if err := isPortAvailable(httpsVhostPort); err != nil {
		return fmt.Errorf("HTTPS vhost port %d is not available: %v", httpsVhostPort, err)
	}

	// Ensure /tmp exists since we're using scratch base image
	if err := os.MkdirAll("/tmp", 0755); err != nil {
		return fmt.Errorf("failed to create /tmp: %v", err)
	}

	tempDir, err := os.MkdirTemp("", "frps-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tempDir) // Clean up temporary directory

	configContent := fmt.Sprintf(FRPS_TEMPLATE, controlPort, httpVhostPort, httpsVhostPort, token)
	configPath := filepath.Join(tempDir, "frps.toml")

	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		return err
	}

	cmd := exec.Command(binaryPath, "-c", configPath)
	cmd.Dir = tempDir
	cmd.Stdout = os.Stdout
	fmt.Printf("FRPS: Executing command: %s -c %s in dir %s\n", binaryPath, configPath, tempDir)
	if err := cmd.Start(); err != nil {
		fmt.Printf("FRPS: Error starting command: %v\n", err)
		return err
	}
	fmt.Printf("FRPS: Command started successfully\n")

	return runAndWaitWithSignalForwarding(ctx, cmd)
}

// GenerateProxyConfig generates FRP proxy configuration based on source and destination URLs
func GenerateProxyConfig(src, dst string, certPath, keyPath string) (string, error) {
	srcURL, err := url.Parse(src)
	if err != nil {
		return "", err
	}
	dstURL, err := url.Parse(dst)
	if err != nil {
		return "", err
	}

	name := fmt.Sprintf("%x", sha256.Sum256([]byte(src+dst)))[:32]

	var config string
	switch {
	case strings.HasPrefix(src, "https://") && strings.HasPrefix(dst, "https://"):
		config = fmt.Sprintf(FRPC_TEMPLATE_HTTPS_TUNNEL,
			name, dstURL.Hostname(), srcURL.Hostname(), GetPort(srcURL, 443),
			certPath, keyPath)
	case strings.HasPrefix(src, "http://") && strings.HasPrefix(dst, "https://"):
		config = fmt.Sprintf(FRPC_TEMPLATE_HTTPS_TERMINATOR,
			name, dstURL.Hostname(), srcURL.Hostname(), GetPort(srcURL, 80),
			certPath, keyPath)
	case strings.HasPrefix(src, "http://") && strings.HasPrefix(dst, "http://"):
		config = fmt.Sprintf(FRPC_TEMPLATE_HTTP_TERMINATOR,
			name, dstURL.Hostname(), srcURL.Hostname(), GetPort(srcURL, 80))
	case strings.HasPrefix(src, "tcp://"):
		config = fmt.Sprintf(FRPC_TEMPLATE_BASIC,
			name, "tcp", srcURL.Hostname(), GetPort(srcURL, 0), GetPort(dstURL, 0))
	case strings.HasPrefix(src, "udp://"):
		config = fmt.Sprintf(FRPC_TEMPLATE_BASIC,
			name, "udp", srcURL.Hostname(), GetPort(srcURL, 0), GetPort(dstURL, 0))
	default:
		return "", fmt.Errorf("unsupported protocol combination: %s -> %s", src, dst)
	}

	return config, nil
}

// GetPort extracts port from URL or returns default
func GetPort(u *url.URL, defaultPort int) int {
	if u.Port() != "" {
		if port, err := strconv.Atoi(u.Port()); err == nil {
			return port
		}
	}
	return defaultPort
}

// GenerateSelfSignedCert generates a self-signed TLS certificate for testing
func GenerateSelfSignedCert() (tls.Certificate, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, err
	}

	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Organization: []string{"Test"},
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour * 24 * 180),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(priv)})

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, err
	}

	return cert, nil
}

func FRPC(ctx context.Context, token, frpsURL, src, dst string, certPath, keyPath string) error {
	binaryPath, err := getFRPCBinaryPath()
	if err != nil {
		return err
	}

	// Ensure /tmp exists since we're using scratch base image
	if err := os.MkdirAll("/tmp", 0755); err != nil {
		return fmt.Errorf("failed to create /tmp: %v", err)
	}

	tempDir, err := os.MkdirTemp("", "frpc-*")
	if err != nil {
		return err
	}

	defer func() {
		fmt.Println("Cleaning up temporary files...")
		os.RemoveAll(tempDir)
	}()

	parsedURL, err := url.Parse(frpsURL)
	fmt.Println("Parsed URL:", frpsURL)
	if err != nil {
		return err
	}

	serverAddr := parsedURL.Hostname()
	serverPort := GetPort(parsedURL, 7000)

	// Handle cert and key files if provided
	if certPath != "" && keyPath != "" {
		fmt.Printf("FRPC: Using provided cert file path: %s\n", certPath)
		fmt.Printf("FRPC: Using provided key file path: %s\n", keyPath)
	}

	proxyConfig, err := GenerateProxyConfig(src, dst, certPath, keyPath)
	if err != nil {
		return err
	}

	configContent := fmt.Sprintf(`serverAddr = "%s"
serverPort = %d
auth.token = "%s"
%s`, serverAddr, serverPort, token, proxyConfig)

	configPath := filepath.Join(tempDir, "frpc.toml")
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		return err
	}

	cmd := exec.Command(binaryPath, "-c", configPath)
	cmd.Dir = tempDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	defer func() {
		fmt.Println("Cleaning up temporary FRPC files...")
		os.RemoveAll(tempDir)
	}()

	if err := cmd.Start(); err != nil {
		return err
	}

	return runAndWaitWithSignalForwarding(ctx, cmd)
}
