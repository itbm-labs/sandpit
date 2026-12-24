package gateway

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestBalancedDockerHubBucket checks the balanced preset for the S3 bucket
// of Docker Hub. S3 finds the bucket from the Host header, so a connection
// for the bucket of Docker Hub must not carry a request for another bucket,
// and the guest must not write to the bucket.
func TestBalancedDockerHubBucket(t *testing.T) {
	const bucket = "docker-images-prod.s3.dualstack.us-east-1.amazonaws.com"
	h := newHarness(t, "default: balanced\n")
	var hosts []string
	h.upstreamTLS("34.100.0.77", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts = append(hosts, r.Method+" "+r.Host)
		fmt.Fprint(w, "layer")
	}), bucket)
	for _, tc := range []struct {
		method, host string
		want         int
	}{
		{"GET", bucket, http.StatusOK},
		{"HEAD", bucket, http.StatusOK},
		{"PUT", bucket, http.StatusForbidden},
		{"POST", bucket, http.StatusForbidden},
		{"GET", "other.s3.dualstack.us-east-1.amazonaws.com", http.StatusMisdirectedRequest},
		{"PUT", "other.s3.dualstack.us-east-1.amazonaws.com", http.StatusMisdirectedRequest},
	} {
		conn := tls.Client(h.open("34.100.0.77:443"), &tls.Config{ServerName: bucket, RootCAs: h.roots, NextProtos: []string{"http/1.1"}})
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		req := tc.method + " /registry-v2/blob HTTP/1.1\r\nHost: " + tc.host + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
		if _, err := conn.Write([]byte(req)); err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.host, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: tc.method})
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.host, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s: status %d, want %d", tc.method, tc.host, resp.StatusCode, tc.want)
		}
	}
	if len(hosts) != 2 || hosts[0] != "GET "+bucket || hosts[1] != "HEAD "+bucket {
		t.Errorf("the bucket got %q", hosts)
	}
	if d := h.engine.Decide(t.Context(), policy.Request{Host: "other.s3.dualstack.us-east-1.amazonaws.com", Port: 443}); d.Action == policy.Allow {
		t.Error("the preset allows another bucket")
	}
}
