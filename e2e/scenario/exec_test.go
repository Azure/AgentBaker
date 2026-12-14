package scenario

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const execProxy502 = `Internal error occurred: error sending request: Post "https://192.0.2.10:10250/exec/pod/container": proxy error from 127.0.0.1:9443 while dialing 192.0.2.10:10250, code 502: 502 Bad Gateway`

func TestExecOnPodProxy502(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failures     int32
		message      string
		nonzero      bool
		cancel       bool
		wantError    bool
		wantAttempts int32
	}{
		{name: "recovery", failures: 2, message: execProxy502, wantAttempts: 3},
		{name: "exhaustion", failures: 3, message: execProxy502, wantError: true, wantAttempts: 3},
		{name: "other proxy status", failures: 3, message: strings.ReplaceAll(execProxy502, "502", "503"), wantError: true, wantAttempts: 1},
		{name: "command exit", nonzero: true, wantAttempts: 1},
		{name: "cancellation", failures: 3, message: execProxy502, cancel: true, wantError: true, wantAttempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			failure, err := json.Marshal(metav1.Status{
				Status:  metav1.StatusFailure,
				Reason:  metav1.StatusReasonInternalError,
				Code:    http.StatusInternalServerError,
				Message: tc.message,
			})
			require.NoError(t, err)
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := attempts.Add(1)
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"v5.channel.k8s.io"}})
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				status := []byte(`{"status":"Success"}`)
				if attempt <= tc.failures {
					status = failure
				} else if tc.nonzero {
					status = []byte(`{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"28"}]}}`)
				}
				for _, frame := range [][]byte{
					append([]byte{1}, fmt.Sprintf("stdout-%d", attempt)...),
					append([]byte{2}, execProxy502...),
					append([]byte{3}, status...),
				} {
					if err := conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
						t.Error(err)
						return
					}
				}
				if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
					t.Error(err)
				}
				if tc.cancel {
					cancel()
				}
			}))
			defer server.Close()
			config := &rest.Config{Host: server.URL}
			client, err := kubernetes.NewForConfig(config)
			require.NoError(t, err)
			result, err := execOnPod(ctx, &Kubeclient{RESTConfig: config, Typed: client},
				"default", "debug", []string{"systemctl", "cat", "example.service"})
			assert.Equal(t, tc.wantAttempts, attempts.Load())
			if tc.wantError {
				require.Error(t, err)
				assert.Nil(t, result)
				if tc.cancel {
					assert.ErrorIs(t, err, context.Canceled)
				} else {
					assert.ErrorContains(t, err, tc.message)
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			code := "0"
			if tc.nonzero {
				code = "28"
			}
			assert.Equal(t, code, result.exitCode)
			assert.Equal(t, fmt.Sprintf("stdout-%d", tc.wantAttempts), result.stdout)
			assert.Equal(t, execProxy502, result.stderr)
		})
	}
}

func TestIsRetryableConnectionErrorProxy502(t *testing.T) {
	assert.True(t, isRetryableConnectionError(errors.New(execProxy502)))
	for _, message := range []string{
		"HTTP 502 Bad Gateway",
		strings.ReplaceAll(execProxy502, "502", "5020"),
		strings.ReplaceAll(execProxy502, "502", "403"),
		"command terminated with exit code 28",
	} {
		assert.False(t, isRetryableConnectionError(errors.New(message)), message)
	}
}

// A slow Windows upload must not close the SSH transport that concurrent validators share.
func TestRunSSHCommandToleratesSlowWindowsUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, hostKey, err := ed25519.GenerateKey(nil)
		require.NoError(t, err)
		signer, err := ssh.NewSignerFromKey(hostKey)
		require.NoError(t, err)
		clientConn, serverConn := newBufferedConnPair()
		serverDone := make(chan struct{})
		go func() {
			defer close(serverDone)
			defer serverConn.Close()
			config := &ssh.ServerConfig{NoClientAuth: true}
			config.AddHostKey(signer)
			server, channels, requests, err := ssh.NewServerConn(serverConn, config)
			if err != nil {
				return
			}
			defer server.Close()
			go ssh.DiscardRequests(requests)
			for incoming := range channels {
				channel, channelRequests, err := incoming.Accept()
				if err != nil {
					return
				}
				go func() {
					defer channel.Close()
					for request := range channelRequests {
						var exec struct{ Command string }
						if request.Type != "exec" || ssh.Unmarshal(request.Payload, &exec) != nil {
							_ = request.Reply(false, nil)
							continue
						}
						_ = request.Reply(true, nil)
						if strings.Contains(exec.Command, " -Command ") {
							time.Sleep(15 * time.Second)
							_, _ = io.Copy(io.Discard, channel)
						} else {
							_, _ = channel.Write([]byte("SSH_CONNECTION_OK"))
						}
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
						return
					}
				}()
			}
		}()

		conn, channels, requests, err := ssh.NewClientConn(clientConn, "pipe", &ssh.ClientConfig{
			User: "azureuser", HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		})
		require.NoError(t, err)
		client := newSSHClient(ssh.NewClient(conn, channels, requests))
		defer func() {
			_ = client.Close()
			<-serverDone
		}()

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		result, err := runSSHCommand(ctx, client, "echo 'SSH_CONNECTION_OK'", true)
		require.NoError(t, err)
		assert.Equal(t, "0", result.exitCode)
		assert.Equal(t, "SSH_CONNECTION_OK", result.stdout)
	})
}

// newBufferedConnPair returns an in-memory connection pair for synctest.
// net.Pipe is unbuffered, and both SSH peers send their version string before reading.
func newBufferedConnPair() (net.Conn, net.Conn) {
	aToB := make(chan []byte, 1024)
	bToA := make(chan []byte, 1024)
	a := &bufferedConn{in: bToA, out: aToB, closed: make(chan struct{})}
	b := &bufferedConn{in: aToB, out: bToA, closed: make(chan struct{})}
	a.peer, b.peer = b, a
	return a, b
}

type bufferedConn struct {
	in, out   chan []byte
	pending   []byte
	closed    chan struct{}
	closeOnce sync.Once
	peer      *bufferedConn
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	if len(c.pending) == 0 {
		select {
		case c.pending = <-c.in:
		case <-c.closed:
			return 0, net.ErrClosed
		case <-c.peer.closed:
			return 0, io.EOF
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *bufferedConn) Write(p []byte) (int, error) {
	select {
	case c.out <- append([]byte(nil), p...):
		return len(p), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-c.peer.closed:
		return 0, io.ErrClosedPipe
	}
}

func (c *bufferedConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func (c *bufferedConn) LocalAddr() net.Addr              { return &net.UnixAddr{Name: "local", Net: "pipe"} }
func (c *bufferedConn) RemoteAddr() net.Addr             { return &net.UnixAddr{Name: "remote", Net: "pipe"} }
func (c *bufferedConn) SetDeadline(time.Time) error      { return nil }
func (c *bufferedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *bufferedConn) SetWriteDeadline(time.Time) error { return nil }
