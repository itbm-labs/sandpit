package tray

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
)

// TestHostRegistered checks the watcher check in a private session bus:
// with no watcher, with a watcher and no tray host, and with a host.
func TestHostRegistered(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	addr := dbustest.StartBus(t)
	conn := dbustest.Connect(t, addr)
	ok, err := HostRegistered(ctx, conn)
	if err != nil || ok {
		t.Errorf("with no watcher: %v, %v", ok, err)
	}

	dbustest.NewWatcher(t, addr, false)
	if err := dbustest.WaitName(ctx, conn, WatcherName); err != nil {
		t.Fatal(err)
	}
	ok, err = HostRegistered(ctx, conn)
	if err != nil || ok {
		t.Errorf("with a watcher and no host: %v, %v", ok, err)
	}

	addr2 := dbustest.StartBus(t)
	conn2 := dbustest.Connect(t, addr2)
	dbustest.NewWatcher(t, addr2, true)
	if err := dbustest.WaitName(ctx, conn2, WatcherName); err != nil {
		t.Fatal(err)
	}
	ok, err = HostRegistered(ctx, conn2)
	if err != nil || !ok {
		t.Errorf("with a watcher and a host: %v, %v", ok, err)
	}
}

// TestWaitItem checks the wait for the item name of a process.
func TestWaitItem(t *testing.T) {
	addr := dbustest.StartBus(t)
	conn := dbustest.Connect(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if waitItemOnBus(ctx, conn, 4242) {
		t.Fatal("the item name has an owner")
	}
	owner := dbustest.Connect(t, addr)
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = owner.RequestName(ItemName(4242), 0)
	}()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	if !waitItemOnBus(ctx2, conn, 4242) {
		t.Fatal("no owner of the item name")
	}
}
