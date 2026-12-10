package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/exchange"
	"github.com/gotd/td/mtproto"
	"github.com/gotd/td/pool"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgtest"
	"github.com/gotd/td/transport"
)

func TestMediaWireUsesSignedHandshakeAndSharesAuthorization(t *testing.T) {
	const fileDC = 5
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var authorized atomic.Bool
	part := []byte("media from DC5")
	handler := tgtest.NewDispatcher().
		HandleFunc(tg.AuthImportAuthorizationRequestTypeID, func(server *tgtest.Server, request *tgtest.Request) error {
			authorized.Store(true)
			return server.SendResult(request, &tg.AuthAuthorization{User: &tg.User{ID: 42}})
		}).
		HandleFunc(tg.UploadGetFileRequestTypeID, func(server *tgtest.Server, request *tgtest.Request) error {
			if !authorized.Load() {
				t.Error("received a download before authorization")
			}
			return server.SendResult(request, &tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: part})
		})
	server := tgtest.NewServer(tgtest.NewPrivateKey(privateKey), tgtest.UnpackInvoke(handler), tgtest.ServerOptions{DC: -fileDC})
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(ctx, transport.Listen(listener)) }()
	defer func() {
		cancel()
		<-serverDone
	}()

	address := listener.Addr().(*net.TCPAddr)
	resolver := dcs.DefaultResolver()
	dial := func(ctx context.Context) (transport.Conn, error) {
		return resolver.MediaOnly(ctx, fileDC, dcs.List{Options: []tg.DCOption{
			{ID: fileDC, IPAddress: address.IP.String(), Port: address.Port, MediaOnly: true},
		}})
	}
	state := &mediaKeySession{session: pool.NewSyncSession(pool.Session{DC: fileDC}), ready: make(chan struct{})}
	device := gotd.DeviceConfig{}
	device.SetDefaults()
	var wires [2]*mediaWire
	start := func(i int) {
		options, _ := state.session.Options(mtproto.Options{PublicKeys: []exchange.PublicKey{server.Key()}, Handler: state})
		wire := newMediaWire(fileDC, false, dial, options, 1234, device)
		wires[i] = wire
		done := make(chan error, 1)
		go func() { done <- wire.Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		select {
		case <-wire.Ready():
		case err := <-done:
			done <- err
			t.Fatalf("media handshake failed: %v", err)
		case <-ctx.Done():
			t.Fatal("media handshake timed out")
		}
	}

	start(0)
	if _, err := tg.NewClient(wires[0]).AuthImportAuthorization(ctx, &tg.AuthImportAuthorizationRequest{ID: 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-state.ready:
	case <-ctx.Done():
		t.Fatal("server session key was not captured")
	}
	key := state.session.Load().AuthKey
	if key.Zero() || state.session.Load().DC != fileDC {
		t.Fatal("missing media authorization key or changed routing DC")
	}
	start(1)
	response, err := tg.NewClient(wires[1]).UploadGetFile(ctx, &tg.UploadGetFileRequest{
		Location: &tg.InputDocumentFileLocation{ID: 1}, Limit: downloadPartSize,
	})
	if err != nil {
		t.Fatal(err)
	}
	if file, ok := response.(*tg.UploadFile); !ok || !bytes.Equal(file.Bytes, part) || state.session.Load().AuthKey != key {
		t.Fatal("second media connection did not reuse the authorized key or returned the wrong bytes")
	}
}

func TestMediaHandshakeUsesSignedTestDCOffset(t *testing.T) {
	if got := mediaHandshakeDC(5, true); got != -10005 {
		t.Fatalf("test media handshake DC = %d, want -10005", got)
	}
}
