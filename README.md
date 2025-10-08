# Aquaduct CLI

This repo contains code for the Aquaduct CLI, which can be used to manage tunnels with Aquaduct.  Some of these commands require an aquaduct.dev API key, but not all.

## `aquaduct` CLI

The CLI supports a few different commands:

### FRP Commands

These commands use `frp` to proxy traffic:

 - `aquauduct host --control-port 9092 --http-port 80 --https-port 443 --token asd23rtsdafs3`
   Host a proxy endpoint.
 - `aquauduct tunnel --cert-path /tmp/cert.pem --key-path /tmp/key.pem --token asd23rtsdafs3 --host frp://aquaduct.dev:9092 http://localhost:8080 https://aquaduct.dev`
   Forward traffic using the proxy endpoint at `aquaduct.dev:9092` from `https://aquaduct.dev` to `http://localhost:8080`.

### DDNS Commands

These commands use the CloudFlare API and your token to manage DNS records.

 - `aquaduct ddns list aquaduct.dev`
    List all DNS records for `aquaduct.dev`
 - `aquaduct ddns add aquaduct.dev 172.43.12.3`
    Add a new `A` record for `aquaduct.dev` pointing to `172.43.12.3`
 - `aquaduct ddns remove aquaduct.dev 172.43.12.3`
    Remove the `A` record for `aquaduct.dev` pointing to `172.43.12.3`, if it exists
 - `aquaduct ddns sync aquaduct.dev 172.43.12.3 172.43.12.4 172.43.12.5`
    Sync the `A` records for `aquaduct.dev` to exactly point to `172.43.12.3`, `172.43.12.4`, and `172.43.12.5`

### Utility Commands

These commands are useful for other tasks.

 - `aquaduct probe --create-host`
   Determine if this node has a public IPv4 address.
 - `aquaduct probe --create-host prometheus`
   Determine if this node has a public IPv4 address, and create an `AquaductBastion` for it if so.
### Operator Commands

Run `aquaduct operator` to start the Operator.

## `aquaduct` Operator

The `aquaduct` Operator is designed to make exposing a Kubernetes homelab to the internet easy.  
It's written with `controller-runtime` and tested with `envtest`.
It invokes the `aquaduct` CLI by using container `ghcr.io/rohits2/aquaduct` with specific args.

It has a few CRDs to do so:

### `cert-manager`

The operator relies on `cert-manager` being installed, and an `Issuer` for Cloudflare existing.  Any reconciler which interacts with `cert-manager` should check for this `Issuer` in `aquaduct-system`, and if it doesn't exist, create it.  Use the `CLOUDFLARE_API_TOKEN` and `LETSENCRYPT_EMAIL` envvars.

### `AquaductBastion`

This CRD is automatically created by `aquaduct probe --create-host` and represents a Bastion.  It contains a few bits of information:
 - the host's public IP
 - the status of the host deployment
 - the host's access token (64 characters, randomly assigned on creation)

This CRD is used to control a `Deployment` of `aquaduct host`, using the host network of the bastion.  
The deployment is updated to maintain an instance of `aquaduct host` running on the single host node with host network access.

The one exception to this is if the deployment status is set to `External` in which case no deployment is created (the host is running outside the cluster).  Status `External` bastions are reconciled by `AquaductTaaS`.

### `AquaductTunnel`

This CRD is used to represent a tunnel. It is used to control multiple `Deployment`s of `aquaduct tunnel`.  It has the following features:
 - It can specify which `AquaductBastion`s tunnel deployments should connect to for load balancing
    - If it specifies none, it will be deployed to all `AquaductBastion`s
 - No tokens are stored in the AquaductTunnel CRD.  Instead, they are fetched from `AquaductBastion` resources and are directly injected into the tunnel deployments.
 - No certificates are stored in the Aquaduct tunnel.  Instead, `cert-manager` certificates are fetched and mounted into tunnel deployments.
 - Check for existing certificates and report error status/events when none exist with a message to create an `AquaductDomain`
 

### `AquaductDomain`

This CRD stores information mapping each domain to at least one `AquaductBastion`.  It is used to:
 - create `cert-manager` `Certificate`s for https domains, using LetsEncrypt with the `dns01` resolver
 - create and update a `CronJob` to invoke `aquaduct ddns sync` to periodically sync DNS records to `AquaductBastion` IPs
   - monitor the `CronJob` status and sync it into the `AquaductDomain` status, so that failed DNS updates are reported
 - read `AquaductBastion` IPs and sync them into the domain status
   - If the domain doesn't specify any `AquaductBastion`, assume it applies to all of them

### `AquaductTaaS`

This CRD stores information about the user's online `aquaduct.dev` account.  Specifically, it stores the user's long-lived access token.  Then, by connecting to `api.aquaduct.dev`, it reconciles the following information into the cluster:

 - Any `External` (i.e. hosted in the cloud) `AquaductBastion`s and their tokens
 - Values for `LETSENCRYPT_EMAIL` and `CLOUDFLARE_API_TOKEN`

It will read the user's account settings, and then optionally sync the following data back to `api.aquaduct.dev`:

 - Prometheus metrics from `AquaductBastion` instances in the cluster
 - Any bastions hosted in the cluster and their tokens