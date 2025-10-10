# FRP Secure Go Library Implementation Specification

This document outlines the requirements for replacing the current frpc/frps binary execution with a secure, homebuilt Go library implementation of the Fast Reverse Proxy (FRP) protocol.

## Overview

FRP is a fast reverse proxy that enables exposing local servers behind NATs and firewalls to the internet. In the Aquaduct project, FRP is used to create secure tunnels for proxying traffic from public endpoints to internal services.

Currently, the implementation relies on external pre-compiled frpc (client) and frps (server) binaries executed as subprocesses. This specification defines the requirements for a native Go library that provides the same functionality through direct function calls, maintaining API compatibility while enhancing security.

## Current Implementation

The existing code in `frp.go` provides wrapper functions that:
- Generate TOML configuration files for frpc/frps
- Execute the external binaries with generated configs
- Handle process lifecycle and signal forwarding

The new implementation will replace binary execution with native Go code, providing the same functionality through library function calls.

## Requirements

### Functional Requirements

#### FRP Server (FRPS)
- **Control Port**: Listen on a configurable TCP port for client connections
- **Authentication**: Support token-based authentication for client connections
- **Virtual Hosting**:
  - HTTP virtual host port (default: 80)
  - HTTPS virtual host port (default: 443)
- **Proxy Management**: Accept and manage multiple proxy connections from clients
- **Library API**: Provide a `FRPS(ctx context.Context, token string, controlPort int, httpVhostPort, httpsVhostPort int) error` function

#### FRP Client (FRPC)
- **Server Connection**: Connect to FRPS server with authentication
- **Proxy Types**:
  - **TCP Proxy**: Forward TCP connections
  - **UDP Proxy**: Forward UDP packets
  - **HTTP Proxy**: Forward HTTP traffic with optional SSL termination
  - **HTTPS Proxy**: Forward HTTPS traffic with optional SSL bridging
- **Plugin Support**: Implement core plugins (http2http, https2http, https2https)
- **Library API**: Provide a `FRPC(ctx context.Context, token, frpsURL, src, dst string, certPath, keyPath string) error` function

#### Proxy Configurations
1. **HTTP to HTTP** (`http2http`): Terminate HTTP and forward to HTTP backend
2. **HTTP to HTTPS** (`https2http`): Terminate HTTPS and forward to HTTP backend
3. **HTTPS to HTTPS** (`https2https`): Bridge HTTPS connections
4. **TCP/UDP**: Direct forwarding

### Security Requirements

#### TLS Implementation
- **Certificate Management**: Support loading TLS certificates from files
- **Self-Signed Certificates**: Generate secure self-signed certificates for testing
- **Certificate Validation**: Proper certificate chain validation
- **TLS Versions**: Support TLS 1.2 and 1.3, disable insecure versions
- **Cipher Suites**: Use secure cipher suites only

#### Authentication
- **Token Authentication**: Secure token-based authentication between client and server
- **Connection Security**: All control and data connections must be encrypted
- **Token Storage**: Never log or expose authentication tokens

#### Network Security
- **Input Validation**: Validate all incoming data and configurations
- **Resource Limits**: Implement connection and bandwidth limits
- **Timeout Handling**: Proper timeout handling to prevent resource exhaustion
- **Access Control**: Restrict proxy access to authorized clients only

#### Code Security
- **Memory Safety**: Use Go's memory safety features
- **Input Sanitization**: Sanitize all user inputs
- **Error Handling**: Secure error messages that don't leak sensitive information
- **Dependency Security**: Use vetted, secure dependencies
- **Code Review**: Implementation must undergo security review

### Performance Requirements

- **Throughput**: Maintain or exceed current FRP performance
- **Latency**: Minimize proxy latency
- **Concurrency**: Handle multiple concurrent connections efficiently
- **Resource Usage**: Optimize memory and CPU usage
- **Scalability**: Support large numbers of proxies and connections

### Compatibility Requirements

- **API Compatibility**: Maintain the same public function signatures as current `frp.go` functions (`FRPS`, `FRPC`, etc.)
- **Test Compatibility**: Pass all existing integration tests
- **Behavioral Compatibility**: Provide identical functionality and behavior to the current binary-based implementation

### Communication Protocol

The new implementation will use gRPC with streaming RPCs for efficient, bidirectional communication between frps and frpc:

#### Control Connection
- **Protocol**: gRPC with bidirectional streaming RPC
- **Authentication**: Token-based authentication in initial handshake
- **Message Types**:
  - `RegisterProxy`: Client registers a new proxy with server
  - `ProxyRegistered`: Server confirms proxy registration and provides proxy ID
  - `Heartbeat`: Periodic keepalive messages
  - `CloseProxy`: Clean shutdown of proxy connections

#### Data Connection
- **Protocol**: gRPC streaming RPCs for data transfer
- **Connection Types**:
  - **TCP/UDP Streaming**: Bidirectional streams for raw TCP/UDP data
  - **HTTP Streaming**: Streamed HTTP requests/responses with headers and body chunks
  - **HTTPS Streaming**: Encrypted streams with TLS termination information
- **Flow Control**: Built-in gRPC flow control prevents buffer overflow
- **Connection Multiplexing**: Multiple proxy streams over single gRPC connection

#### Security
- **TLS Encryption**: All gRPC connections use TLS 1.3
- **Mutual Authentication**: Server and client certificates for mutual TLS
- **Token Validation**: Authentication tokens validated on connection establishment
- **Message Encryption**: Sensitive metadata encrypted in transit

#### Connection Lifecycle
1. **Establishment**: Client initiates gRPC connection with authentication
2. **Registration**: Client registers proxies via control stream
3. **Data Transfer**: Bidirectional streaming for proxy traffic
4. **Termination**: Graceful shutdown with connection cleanup

### Implementation Guidelines

#### Architecture
- **Modular Design**: Separate server, client, and proxy logic into distinct packages
- **gRPC Services**: Define protobuf services for control and data planes
- **Protocol Buffers**: Use protobuf for message serialization and service definitions
- **Library APIs**: Provide simple, clean function interfaces for starting servers and clients
- **Context Support**: All long-running operations should accept and respect context.Context for cancellation
- **Error Handling**: Comprehensive error handling with proper logging
- **No External Dependencies**: Implement core FRP protocol without relying on external binaries

#### Code Quality
- **Documentation**: Comprehensive code documentation
- **Testing**: Unit tests, integration tests, and security tests
- **Logging**: Detailed logging for debugging without exposing secrets
- **Code Style**: Follow Go best practices and project conventions

#### Security Best Practices
- **Principle of Least Privilege**: Run with minimal required permissions
- **Secure Defaults**: Secure default configurations
- **Audit Logging**: Log security-relevant events
- **Vulnerability Management**: Regular security updates and patches

### Migration Plan

1. **Phase 1**: Define protobuf schemas and gRPC service interfaces
2. **Phase 2**: Implement basic gRPC server and client infrastructure with authentication
3. **Phase 3**: Implement core TCP/UDP proxy functionality over gRPC streams
4. **Phase 4**: Add HTTP/HTTPS proxy support with streaming
5. **Phase 5**: Implement advanced features (plugins, virtual hosting)
6. **Phase 6**: Security hardening, TLS, and performance optimization
7. **Phase 7**: Integration testing and deployment

### Testing Requirements

- **Unit Tests**: Test individual components
- **Integration Tests**: Test end-to-end functionality
- **Security Tests**: Penetration testing and vulnerability assessment
- **Performance Tests**: Benchmark against current implementation
- **Compatibility Tests**: Ensure existing tests pass

### Success Criteria

- All existing integration tests pass
- Security audit passes without critical vulnerabilities
- Performance meets or exceeds current implementation
- Code is maintainable and well-documented
- Implementation is production-ready

## References

- [FRP Project](https://github.com/fatedier/frp)
- [Current Implementation](./frp.go)
- [Integration Tests](./frp_test.go)