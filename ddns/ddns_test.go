package ddns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	cloudflare "github.com/cloudflare/cloudflare-go"
	"github.com/stretchr/testify/assert"
)

func TestMain(m *testing.M) {
	// Set a dummy API token for tests
	os.Setenv("CLOUDFLARE_API_TOKEN", "dummy-token")
	code := m.Run()
	os.Unsetenv("CLOUDFLARE_API_TOKEN")
	os.Exit(code)
}

func TestNewDDNSClient(t *testing.T) {
	ctx := context.Background()
	client, err := NewDDNSClient(ctx, "test-token")
	assert.NoError(t, err)
	assert.NotNil(t, client)
	assert.NotNil(t, client.api)
}

func TestGetZoneID(t *testing.T) {
	// Mock Cloudflare API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/zones", r.URL.Path)
		assert.Equal(t, "GET", r.Method)
		assert.Contains(t, r.URL.RawQuery, "name=example.com")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"test-zone-id","name":"example.com"}]}`)
	}))
	defer server.Close()

	ctx := context.Background()
	api, err := cloudflare.NewWithAPIToken("test-token", cloudflare.BaseURL(server.URL))
	assert.NoError(t, err)
	client := &DDNSClient{api: api, ctx: ctx}

	zoneID, err := client.getZoneID("www.example.com")
	assert.NoError(t, err)
	assert.Equal(t, "test-zone-id", zoneID)

	zoneID, err = client.getZoneID("example.com")
	assert.NoError(t, err)
	assert.Equal(t, "test-zone-id", zoneID)

	// Test invalid domain
	_, err = client.getZoneID("invalid")
	assert.Error(t, err)
}

func TestListRecords(t *testing.T) {
	// Mock Cloudflare API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"test-zone-id","name":"example.com"}]}`)
		case "/zones/test-zone-id/dns_records":
			assert.Equal(t, "GET", r.Method)
			assert.Contains(t, r.URL.RawQuery, "type=A")
			assert.Contains(t, r.URL.RawQuery, "name=www.example.com")

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"rec1","type":"A","name":"www.example.com","content":"1.2.3.4","proxied":false}]}`)
		default:
			http.Error(w, "Not Found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	api, err := cloudflare.NewWithAPIToken("test-token", cloudflare.BaseURL(server.URL))
	assert.NoError(t, err)
	client := &DDNSClient{api: api, ctx: ctx}

	records, err := client.ListRecords("www.example.com")
	assert.NoError(t, err)
	assert.Len(t, records, 1)
	assert.Equal(t, "rec1", records[0].ID)
	assert.Equal(t, "A", records[0].Type)
	assert.Equal(t, "www.example.com", records[0].Name)
	assert.Equal(t, "1.2.3.4", records[0].Content)
}

func TestAddRecord(t *testing.T) {
	// Mock Cloudflare API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"test-zone-id","name":"example.com"}]}`)
		case "/zones/test-zone-id/dns_records":
			assert.Equal(t, "POST", r.Method)
			var record cloudflare.CreateDNSRecordParams
			err := json.NewDecoder(r.Body).Decode(&record)
			assert.NoError(t, err)
			assert.Equal(t, "A", record.Type)
			assert.Equal(t, "new.example.com", record.Name)
			assert.Equal(t, "5.6.7.8", record.Content)

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":{"id":"new-rec-id"}}`)
		default:
			http.Error(w, "Not Found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	api, err := cloudflare.NewWithAPIToken("test-token", cloudflare.BaseURL(server.URL))
	assert.NoError(t, err)
	client := &DDNSClient{api: api, ctx: ctx}

	err = client.AddRecord("new.example.com", "5.6.7.8")
	assert.NoError(t, err)
}

func TestRemoveRecord(t *testing.T) {
	// Mock Cloudflare API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"test-zone-id","name":"example.com"}]}`)
		case "/zones/test-zone-id/dns_records":
			if r.Method == "GET" {
				assert.Contains(t, r.URL.RawQuery, "type=A")
				assert.Contains(t, r.URL.RawQuery, "name=old.example.com")

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"rec-to-remove","type":"A","name":"old.example.com","content":"9.8.7.6","proxied":false}]}`)
			} else {
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
		case "/zones/test-zone-id/dns_records/rec-to-remove":
			assert.Equal(t, "DELETE", r.Method)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true}`)
		default:
			http.Error(w, "Not Found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	api, err := cloudflare.NewWithAPIToken("test-token", cloudflare.BaseURL(server.URL))
	assert.NoError(t, err)
	client := &DDNSClient{api: api, ctx: ctx}

	err = client.RemoveRecord("old.example.com", "9.8.7.6")
	assert.NoError(t, err)
}

func TestSyncRecords(t *testing.T) {
	// Mock Cloudflare API server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zones":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"test-zone-id","name":"example.com"}]}`)
		case "/zones/test-zone-id/dns_records":
			if r.Method == "GET" {
				assert.Contains(t, r.URL.RawQuery, "type=A")
				assert.Contains(t, r.URL.RawQuery, "name=sync.example.com")

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":[{"id":"rec-old","type":"A","name":"sync.example.com","content":"10.0.0.1","proxied":false},{"id":"rec-common","type":"A","name":"sync.example.com","content":"10.0.0.2","proxied":false}]}`)
			} else if r.Method == "POST" {
				var record cloudflare.CreateDNSRecordParams
				err := json.NewDecoder(r.Body).Decode(&record)
				assert.NoError(t, err)
				assert.Equal(t, "A", record.Type)
				assert.Equal(t, "sync.example.com", record.Name)
				assert.Equal(t, "10.0.0.3", record.Content)

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, `{"success":true,"errors":[],"messages":[],"result":{"id":"rec-new"}}`)
			} else {
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
		case "/zones/test-zone-id/dns_records/rec-old":
			assert.Equal(t, "DELETE", r.Method)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, `{"success":true}`)
		default:
			http.Error(w, "Not Found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	api, err := cloudflare.NewWithAPIToken("test-token", cloudflare.BaseURL(server.URL))
	assert.NoError(t, err)
	client := &DDNSClient{api: api, ctx: ctx}

	desiredIPs := []string{"10.0.0.2", "10.0.0.3"}
	err = client.SyncRecords("sync.example.com", desiredIPs)
	assert.NoError(t, err)
}
