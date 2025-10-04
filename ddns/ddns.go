package ddns

import (
	"context"
	"fmt"
	"log"
	"strings"

	cloudflare "github.com/cloudflare/cloudflare-go"
)

// DDNSClient provides methods to interact with Cloudflare DNS API.
type DDNSClient struct {
	api *cloudflare.API
	ctx context.Context
}

// NewDDNSClient creates a new DDNSClient instance.
func NewDDNSClient(ctx context.Context, apiToken string) (*DDNSClient, error) {
	api, err := cloudflare.NewWithAPIToken(apiToken)
	if err != nil {
		return nil, fmt.Errorf("failed to create Cloudflare API client: %w", err)
	}
	return &DDNSClient{api: api, ctx: ctx}, nil
}

// getZoneID retrieves the zone ID for a given domain.
func (c *DDNSClient) getZoneID(domain string) (string, error) {
	// Cloudflare API expects the root domain for ZoneIDByName
	parts := strings.Split(domain, ".")
	if len(parts) < 2 {
		return "", fmt.Errorf("invalid domain format: %s", domain)
	}
	rootDomain := strings.Join(parts[len(parts)-2:], ".")

	zoneID, err := c.api.ZoneIDByName(rootDomain)
	if err != nil {
		return "", fmt.Errorf("failed to get zone ID for %s: %w", rootDomain, err)
	}
	return zoneID, nil
}

// ListRecords lists all A records for a given domain.
func (c *DDNSClient) ListRecords(domain string) ([]cloudflare.DNSRecord, error) {
	zoneID, err := c.getZoneID(domain)
	if err != nil {
		return nil, err
	}

	rc := cloudflare.ZoneIdentifier(zoneID)
	filter := cloudflare.ListDNSRecordsParams{
		Type: "A",
		Name: domain,
	}
	records, _, err := c.api.ListDNSRecords(c.ctx, rc, filter)
	if err != nil {
		return nil, fmt.Errorf("failed to list DNS records for %s: %w", domain, err)
	}
	return records, nil
}

// AddRecord adds a new A record for a given domain and IP address.
func (c *DDNSClient) AddRecord(domain, ipAddress string) error {
	zoneID, err := c.getZoneID(domain)
	if err != nil {
		return err
	}

	rc := cloudflare.ZoneIdentifier(zoneID)
	_, err = c.api.CreateDNSRecord(c.ctx, rc, cloudflare.CreateDNSRecordParams{
		Type:    "A",
		Name:    domain,
		Content: ipAddress,
		TTL:     1, // Automatic TTL
		Proxied: cloudflare.BoolPtr(false),
	})
	if err != nil {
		return fmt.Errorf("failed to add DNS record %s -> %s: %w", domain, ipAddress, err)
	}
	log.Printf("Added DNS record: %s -> %s\n", domain, ipAddress)
	return nil
}

// RemoveRecord removes a specific A record for a given domain and IP address.
func (c *DDNSClient) RemoveRecord(domain, ipAddress string) error {
	zoneID, err := c.getZoneID(domain)
	if err != nil {
		return err
	}

	records, err := c.ListRecords(domain)
	if err != nil {
		return err
	}

	found := false
	for _, r := range records {
		if r.Content == ipAddress {
			err := c.api.DeleteDNSRecord(c.ctx, cloudflare.ZoneIdentifier(zoneID), r.ID)
			if err != nil {
				return fmt.Errorf("failed to remove DNS record %s -> %s (ID: %s): %w", domain, ipAddress, r.ID, err)
			}
			log.Printf("Removed DNS record: %s -> %s (ID: %s)\n", domain, ipAddress, r.ID)
			found = true
		}
	}

	if !found {
		log.Printf("No DNS record found for %s with IP %s to remove.\n", domain, ipAddress)
	}
	return nil
}

// SyncRecords synchronizes A records for a domain to exactly match the provided IP addresses.
func (c *DDNSClient) SyncRecords(domain string, ipAddresses []string) error {
	zoneID, err := c.getZoneID(domain)
	if err != nil {
		return err
	}

	existingRecords, err := c.ListRecords(domain)
	if err != nil {
		return err
	}

	existingIPs := make(map[string]cloudflare.DNSRecord)
	for _, r := range existingRecords {
		existingIPs[r.Content] = r
	}

	desiredIPsMap := make(map[string]bool)
	for _, ip := range ipAddresses {
		desiredIPsMap[ip] = true
	}

	// Add new records
	for _, desiredIP := range ipAddresses {
		if _, exists := existingIPs[desiredIP]; !exists {
			log.Printf("Adding new record: %s -> %s\n", domain, desiredIP)
			rc := cloudflare.ZoneIdentifier(zoneID)
			_, err := c.api.CreateDNSRecord(c.ctx, rc, cloudflare.CreateDNSRecordParams{
				Type:    "A",
				Name:    domain,
				Content: desiredIP,
				TTL:     1, // Automatic TTL
				Proxied: cloudflare.BoolPtr(false),
			})
			if err != nil {
				return fmt.Errorf("failed to add DNS record %s -> %s: %w", domain, desiredIP, err)
			}
		}
	}

	// Remove old records
	for existingIP, record := range existingIPs {
		if _, exists := desiredIPsMap[existingIP]; !exists {
			log.Printf("Removing old record: %s -> %s (ID: %s)\n", domain, existingIP, record.ID)
			err := c.api.DeleteDNSRecord(c.ctx, cloudflare.ZoneIdentifier(zoneID), record.ID)
			if err != nil {
				return fmt.Errorf("failed to remove DNS record %s -> %s (ID: %s): %w", domain, existingIP, record.ID, err)
			}
		}
	}

	log.Printf("Successfully synced DNS records for %s.\n", domain)
	return nil
}
