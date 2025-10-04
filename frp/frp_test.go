package frp_test

import (
	"aquaduct.dev/aquaduct/frp"
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func getFreePort() (int, error) {
	addr, err := net.ResolveTCPAddr("tcp", "localhost:0")
	if err != nil {
		return 0, err
	}
	l, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func getFreePorts(count int) ([]int, error) {
	ports := make([]int, count)
	for i := 0; i < count; i++ {
		port, err := getFreePort()
		if err != nil {
			return nil, err
		}
		ports[i] = port
	}
	return ports, nil
}

type testServer struct {
	server *http.Server
	port   int
}

func startHTTPServer(port int, response string) *testServer {
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(response))
	})}

	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			panic(fmt.Sprintf("HTTP server error: %v", err))
		}
	}()

	return &testServer{server: server, port: port}
}

func startHTTPSServer(port int, response string) (*testServer, string, string) {
	cert, err := frp.GenerateSelfSignedCert()
	Expect(err).To(BeNil())
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(cert.PrivateKey.(*rsa.PrivateKey))})

	server := &http.Server{
		Addr: fmt.Sprintf(":%d", port),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(response))
		}),
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
		},
	}

	go func() {
		if err := server.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
			panic(fmt.Sprintf("HTTPS server error: %v", err))
		}
	}()

	return &testServer{server: server, port: port}, string(certPEM), string(keyPEM)
}

func startTCPServer(ctx context.Context, port int) *testServer {
	go func() {
		listener, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", port))
		if err != nil {
			panic(fmt.Sprintf("TCP server listen error: %v", err))
		}
		defer listener.Close()

		for {
			conn, err := listener.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return // Context cancelled
				}
				panic(fmt.Sprintf("TCP server accept error: %v", err))
			}
			go func(c net.Conn) {
				defer c.Close()
				io.Copy(c, c) // Echo back
			}(conn)
		}
	}()

	return &testServer{port: port}
}

func (ts *testServer) waitForReady() {
	Eventually(func() error {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", ts.port), 100*time.Millisecond)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}).Should(BeNil())
}

func (ts *testServer) shutdown(ctx context.Context) {
	if ts.server != nil {
		ts.server.Shutdown(ctx)
	}
}

type frpSetup struct {
	ctx        context.Context
	cancel     context.CancelFunc
	frpsPort   int
	proxyPort  int
	clientPort int
	errChan    chan error
}

func setupFRP(token string, frpsPort, proxyPort, clientPort int) *frpSetup {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	errChan := make(chan error, 2)

	go func() {
		err := frp.FRPS(ctx, token, frpsPort, proxyPort, clientPort)
		if err != nil {
			errChan <- fmt.Errorf("FRPS error: %v", err)
		}
	}()

	return &frpSetup{
		ctx:        ctx,
		cancel:     cancel,
		frpsPort:   frpsPort,
		proxyPort:  proxyPort,
		clientPort: clientPort,
		errChan:    errChan,
	}
}

func (fs *frpSetup) waitForFRPSReady() {
	Eventually(func() error {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", fs.frpsPort), 300*time.Millisecond)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}, "1s").Should(BeNil())
}

func (fs *frpSetup) startFRPC(srcURL, dstURL string) {
	go func() {
		err := frp.FRPC(fs.ctx, "test_token", fmt.Sprintf("frp://localhost:%d", fs.frpsPort), srcURL, dstURL, "", "")
		if err != nil {
			fs.errChan <- fmt.Errorf("FRPC error: %v", err)
		}
	}()
}

func (fs *frpSetup) waitForFRPCReady(port int) {
	Eventually(func() error {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), 100*time.Millisecond)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}).Should(BeNil())
}

func (fs *frpSetup) cleanup() {
	fs.cancel()
	select {
	case err := <-fs.errChan:
		Expect(err).To(BeNil())
	default:
		// No errors
	}
}

func makeHTTPRequest(url string, expectedStatus int, expectedBody string) {
	client := &http.Client{Timeout: 5 * time.Second}
	Eventually(func() int {
		resp, err := client.Get(url)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}).Should(Equal(expectedStatus))

	Eventually(func() string {
		resp, err := client.Get(url)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}).Should(Equal(expectedBody))
}

func makeHTTPSRequest(url string, expectedStatus int, expectedBody string) {
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	Eventually(func() int {
		resp, err := client.Get(url)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}, "10s").Should(Equal(expectedStatus))

	Eventually(func() string {
		resp, err := client.Get(url)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}).Should(Equal(expectedBody))
}

func testTCPProxy(port int, message string) {
	conn, err := net.Dial("tcp", fmt.Sprintf("localhost:%d", port))
	Expect(err).To(BeNil())
	defer conn.Close()

	_, err = conn.Write([]byte(message))
	Expect(err).To(BeNil())

	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	Expect(err).To(BeNil())
	Expect(string(buffer[:n])).To(Equal(message))
}
func getTestPorts(count int) ([]int, error) {
	return getFreePorts(count)
}

func setupTestContext() (context.Context, context.CancelFunc, chan error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	errChan := make(chan error, 3)
	return ctx, cancel, errChan
}

func logTestCWD() {
	if cwd, err := os.Getwd(); err == nil {
		fmt.Printf("Test CWD: %s\n", cwd)
	} else {
		fmt.Printf("Failed to get CWD: %v\n", err)
	}
}

func startAndWaitForServer(server *testServer) {
	server.waitForReady()
}

func startFRPSAndWait(ctx context.Context, token string, frpsPort, proxyPort, clientPort int, errChan chan error) {
	go func() {
		err := frp.FRPS(ctx, token, frpsPort, proxyPort, clientPort)
		if err != nil {
			errChan <- fmt.Errorf("FRPS error: %v", err)
		}
	}()
	Eventually(func() error {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", frpsPort), 300*time.Millisecond)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}, "1s").Should(BeNil())
}

func startFRPCAndWait(ctx context.Context, token, frpsURL, srcURL, dstURL, cert, key string, errChan chan error, waitPort int) {
	go func() {
		if cert != "" && key != "" {
			tempDir, err := os.MkdirTemp("", "frpc-test-certs-*")
			Expect(err).To(BeNil())
			defer os.RemoveAll(tempDir)

			tempCertFile, err := os.CreateTemp(tempDir, "cert-*.pem")
			Expect(err).To(BeNil())
			defer os.Remove(tempCertFile.Name())
			_, err = tempCertFile.WriteString(cert)
			Expect(err).To(BeNil())
			tempCertFile.Close()
			cert = tempCertFile.Name()

			tempKeyFile, err := os.CreateTemp(tempDir, "key-*.pem")
			Expect(err).To(BeNil())
			defer os.Remove(tempKeyFile.Name())
			_, err = tempKeyFile.WriteString(key)
			Expect(err).To(BeNil())
			tempKeyFile.Close()
			key = tempKeyFile.Name()
		}

		err := frp.FRPC(ctx, token, frpsURL, srcURL, dstURL, cert, key)
		if err != nil {
			errChan <- fmt.Errorf("FRPC error: %v", err)
		}
	}()
	Eventually(func() error {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", waitPort), 100*time.Millisecond)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}).Should(BeNil())
}

func performHTTPTest(url string, expectedStatus int, expectedBody string) {
	client := &http.Client{Timeout: 5 * time.Second}
	Eventually(func() int {
		resp, err := client.Get(url)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}).Should(Equal(expectedStatus))

	Eventually(func() string {
		resp, err := client.Get(url)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}).Should(Equal(expectedBody))
}

func performHTTPSTest(url string, expectedStatus int, expectedBody string) {
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}

	Eventually(func() int {
		resp, err := client.Get(url)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}, "10s").Should(Equal(expectedStatus))

	Eventually(func() string {
		resp, err := client.Get(url)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}).Should(Equal(expectedBody))
}

func performTCPTest(port int, message string) {
	conn, err := net.Dial("tcp", fmt.Sprintf("localhost:%d", port))
	Expect(err).To(BeNil())
	defer conn.Close()

	_, err = conn.Write([]byte(message))
	Expect(err).To(BeNil())

	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	Expect(err).To(BeNil())
	Expect(string(buffer[:n])).To(Equal(message))
}

func cleanupTest(ctx context.Context, cancel context.CancelFunc, servers []*testServer, errChan chan error) {
	for _, server := range servers {
		if server != nil && server.server != nil {
			server.shutdown(ctx)
		}
	}
	cancel()
	select {
	case err := <-errChan:
		Expect(err).To(BeNil())
	default:
		// No errors
	}
}

var _ = Describe("FRP", func() {

	/*Describe("FRPS", func() {
		It("should fail gracefully with invalid token/port", func() {
			err := FRPS(context.Background(), "", 7000, 0, 0)
			Expect(err).ToNot(BeNil())
		})
	})*/

	Describe("GenerateProxyConfig", func() {
		DescribeTable("should generate proxy config",
			func(src, dst string, hasError bool) {
				config, err := frp.GenerateProxyConfig(src, dst, "", "")
				if hasError {
					Expect(err).ToNot(BeNil())
				} else {
					Expect(err).To(BeNil())
					Expect(config).ToNot(BeEmpty())
				}
			},
			Entry("http to https", "http://localhost:8080", "https://example.com", false),
			Entry("https to https", "https://localhost:8443", "https://example.com", false),
			Entry("tcp to tcp", "tcp://localhost:8080", "tcp://example.com:8080", false),
			Entry("invalid scheme", "invalid://localhost", "https://example.com", true),
		)
	})

	Describe("GetPort", func() {
		DescribeTable("should return correct port",
			func(urlStr string, defaultP, expected int) {
				u, _ := url.Parse(urlStr)
				result := frp.GetPort(u, defaultP)
				Expect(result).To(Equal(expected))
			},
			Entry("http with port", "http://example.com:8080", 80, 8080),
			Entry("http without port", "http://example.com", 80, 80),
			Entry("https with port", "https://example.com:8443", 443, 8443),
			Entry("https without port", "https://example.com", 443, 443),
		)
	})

	Describe("FRPC", func() {
		It("should fail gracefully with invalid parameters", func() {
			err := frp.FRPC(context.Background(), "token", "frp://invalid:7000", "http://localhost:8080", "https://example.com", "", "")
			Expect(err).ToNot(BeNil())
		})
	})

	Describe("FRP Integration", func() {
		It("should proxy http2http traffic", func() {
			ports, err := getTestPorts(4)
			Expect(err).To(BeNil())
			httpPort, frpsPort, proxyPort, httpsVhostPort := ports[0], ports[1], ports[2], ports[3]

			ctx, cancel, errChan := setupTestContext()
			defer cancel()

			logTestCWD()

			server := startHTTPServer(httpPort, "Hello from FRP test server")
			startAndWaitForServer(server)

			startFRPSAndWait(ctx, "test_token", frpsPort, proxyPort, httpsVhostPort, errChan)

			startFRPCAndWait(ctx, "test_token", fmt.Sprintf("frp://localhost:%d", frpsPort), fmt.Sprintf("http://localhost:%d", httpPort), fmt.Sprintf("http://localhost:%d", proxyPort), "", "", errChan, proxyPort)

			performHTTPTest(fmt.Sprintf("http://localhost:%d", proxyPort), http.StatusOK, "Hello from FRP test server")

			cleanupTest(ctx, cancel, []*testServer{server}, errChan)
		})

		It("should proxy http2https traffic", func() {
			ports, err := getTestPorts(4)
			Expect(err).To(BeNil())
			httpsPort, frpsPort2, proxyPort2, clientPort := ports[0], ports[1], ports[2], ports[3]

			ctx, cancel, errChan := setupTestContext()
			defer cancel()

			logTestCWD()

			server, certPEM, keyPEM := startHTTPSServer(httpsPort, "Hello from FRP HTTPS test server")
			startAndWaitForServer(server)

			startFRPSAndWait(ctx, "test_token", frpsPort2, clientPort, proxyPort2, errChan)

			startFRPCAndWait(ctx, "test_token", fmt.Sprintf("frp://localhost:%d", frpsPort2), fmt.Sprintf("https://localhost:%d", httpsPort), fmt.Sprintf("https://localhost:%d", clientPort), certPEM, keyPEM, errChan, clientPort)

			performHTTPSTest(fmt.Sprintf("https://localhost:%d", proxyPort2), http.StatusOK, "Hello from FRP HTTPS test server")

			cleanupTest(ctx, cancel, []*testServer{server}, errChan)
		})

		It("should proxy tcp2tcp traffic", func() {
			ports, err := getTestPorts(5)
			Expect(err).To(BeNil())
			tcpPort, frpsPort3, proxyPort3, httpVhostPort3, httpsVhostPort3 := ports[0], ports[1], ports[2], ports[3], ports[4]

			ctx, cancel, errChan := setupTestContext()
			defer cancel()

			logTestCWD()

			server := startTCPServer(ctx, tcpPort)
			startAndWaitForServer(server)

			startFRPSAndWait(ctx, "test_token", frpsPort3, httpVhostPort3, httpsVhostPort3, errChan)

			startFRPCAndWait(ctx, "test_token", fmt.Sprintf("frp://localhost:%d", frpsPort3), fmt.Sprintf("tcp://localhost:%d", tcpPort), fmt.Sprintf("tcp://localhost:%d", proxyPort3), "", "", errChan, proxyPort3)

			performTCPTest(proxyPort3, "Hello from TCP client")

			cleanupTest(ctx, cancel, []*testServer{server}, errChan)
		})
	})
})

func TestFRP(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "FRP Suite")
}
