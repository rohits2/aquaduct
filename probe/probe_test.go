package probe

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetRandomPort(t *testing.T) {
	for i := 0; i < 100; i++ { // Test multiple times for randomness and range
		port, err := GetRandomPort()
		if err != nil {
			t.Fatalf("GetRandomPort failed: %v", err)
		}
		if port < 10000 || port > 65000 {
			t.Errorf("Port %d is out of expected range (10000-65000)", port)
		}
	}
}

func TestStartWebServer(t *testing.T) {
	// Test with a specific port
	testPort := 12345
	mux1 := http.NewServeMux()
	actualPort, serverURL, err := StartWebServer(testPort, mux1)
	if err != nil {
		t.Fatalf("StartWebServer failed: %v", err)
	}
	if actualPort != testPort {
		t.Errorf("Expected port %d, got %d", testPort, actualPort)
	}
	if serverURL != fmt.Sprintf("http://localhost:%d", testPort) {
		t.Errorf("Expected server URL %s, got %s", fmt.Sprintf("http://localhost:%d", testPort), serverURL)
	}

	// Make a request to the server to verify it's running
	resp, err := http.Get(serverURL)
	if err != nil {
		t.Fatalf("Failed to make request to test server: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status OK, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "Aquaduct probe server is running!" {
		t.Errorf("Expected body 'Aquaduct probe server is running!', got '%s'", string(body))
	}

	// Test with random port (port 0)
	randomPort := 0
	mux2 := http.NewServeMux()
	randActualPort, randServerURL, err := StartWebServer(randomPort, mux2)
	if err != nil {
		t.Fatalf("StartWebServer with random port failed: %v", err)
	}
	if randActualPort < 10000 || randActualPort > 65000 {
		t.Errorf("Random port %d is out of expected range (10000-65000)", randActualPort)
	}
	if randServerURL != fmt.Sprintf("http://localhost:%d", randActualPort) {
		t.Errorf("Expected server URL %s, got %s", fmt.Sprintf("http://localhost:%d", randActualPort), randServerURL)
	}

	// Make a request to the random port server
	resp, err = http.Get(randServerURL)
	if err != nil {
		t.Fatalf("Failed to make request to random port test server: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status OK, got %d", resp.StatusCode)
	}
}

func TestGetPublicIP(t *testing.T) {
	// This test will actually hit the live ipify.org service.
	ip, err := GetPublicIP()
	if err != nil {
		t.Fatalf("GetPublicIP failed: %v", err)
	}
	if net.ParseIP(ip) == nil {
		t.Errorf("Invalid IP address returned: %s", ip)
	}
}

func TestCheckAccessibility(t *testing.T) {
	// Test case 1: Accessible server (HTTP 200 OK)
	serverOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer serverOK.Close()

	isAccessible, err := CheckAccessibility(serverOK.URL)
	if err != nil {
		t.Errorf("CheckAccessibility failed for accessible server: %v", err)
	}
	if !isAccessible {
		t.Errorf("Expected accessible server to be accessible, but it was not")
	}

	// Test case 2: Inaccessible server (HTTP 404 Not Found)
	serverNotFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer serverNotFound.Close()

	isAccessible, err = CheckAccessibility(serverNotFound.URL)
	if err == nil {
		t.Errorf("Expected CheckAccessibility to return an error for inaccessible server, but got none")
	}
	if isAccessible {
		t.Errorf("Expected inaccessible server to be inaccessible, but it was accessible")
	}

	// Test case 3: Invalid URL (should return an error)
	isAccessible, err = CheckAccessibility("http://invalid-url-that-does-not-exist")
	if err == nil {
		t.Errorf("Expected CheckAccessibility to return an error for invalid URL, but got none")
	}
	if isAccessible {
		t.Errorf("Expected invalid URL to be inaccessible, but it was accessible")
	}
}
