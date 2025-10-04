package probe

import (
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"time"
)

// GetRandomPort generates a random port between 10000 and 65000.
func GetRandomPort() (int, error) {
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	for {
		port := r.Intn(55001) + 10000 // 10000 to 65000
		listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err == nil {
			listener.Close()
			return port, nil
		}
	}
}

// StartWebServer starts a simple HTTP server on the given port.
// If port is 0, a random port between 10000 and 65000 will be used.
// It returns the actual port used, the URL the server is listening on, or an error.
func StartWebServer(port int, mux *http.ServeMux) (int, string, error) {
	if port == 0 {
		randomPort, err := GetRandomPort()
		if err != nil {
			return 0, "", fmt.Errorf("failed to get a random port: %w", err)
		}
		port = randomPort
	}

	addr := fmt.Sprintf(":%d", port)
	serverURL := fmt.Sprintf("http://localhost%s", addr)

	if mux == nil {
		mux = http.NewServeMux()
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "Aquaduct probe server is running!")
	})

	go func() {
		fmt.Printf("Starting probe web server on %s\n", serverURL)
		if err := http.ListenAndServe(addr, mux); err != nil && err != http.ErrServerClosed {
			fmt.Printf("Error starting probe web server: %v\n", err)
		}
	}()

	// Give the server a moment to start
	time.Sleep(100 * time.Millisecond)

	return port, serverURL, nil
}

// GetPublicIP fetches the public IP address from an external service.
func GetPublicIP() (string, error) {
	resp, err := http.Get("https://api.ipify.org?format=text")
	if err != nil {
		return "", fmt.Errorf("failed to get public IP: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to get public IP, status code: %d", resp.StatusCode)
	}

	ip, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read public IP response: %w", err)
	}

	return string(ip), nil
}

// CheckAccessibility checks if the given URL is accessible.
func CheckAccessibility(url string) (bool, error) {
	resp, err := http.Get(url)
	if err != nil {
		return false, fmt.Errorf("failed to check accessibility of %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return true, nil
	}

	return false, fmt.Errorf("server at %s returned status code: %d", url, resp.StatusCode)
}
