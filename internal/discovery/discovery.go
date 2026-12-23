// Package discovery announces the daemon on the local network, so a paired
// phone can find the laptop again after its IP address changes.
//
// It asks the system's Avahi daemon to do the announcing (over D-Bus) instead
// of running a second mDNS responder next to it.
package discovery

import (
	"fmt"
	"io"

	"github.com/godbus/dbus/v5"
)

const (
	serviceType = "_klip._tcp"

	avahiName = "org.freedesktop.Avahi"
	ifaceAll  = int32(-1) // AVAHI_IF_UNSPEC
	protoAll  = int32(-1) // AVAHI_PROTO_UNSPEC
)

// Advertise publishes the service until the returned Closer is closed. The
// fingerprint lets the phone pick its own laptop when there are several; it is
// public information, and the phone still verifies it over TLS.
func Advertise(name string, port int, fingerprint string) (io.Closer, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("discovery: system bus: %w", err)
	}

	var path dbus.ObjectPath
	err = conn.Object(avahiName, "/").
		Call(avahiName+".Server.EntryGroupNew", 0).Store(&path)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("discovery: avahi: %w", err)
	}

	group := conn.Object(avahiName, path)
	txt := [][]byte{[]byte("v=1"), []byte("fp=" + fingerprint)}
	err = group.Call(avahiName+".EntryGroup.AddService", 0,
		ifaceAll, protoAll, uint32(0), name, serviceType, "", "", uint16(port), txt).Err
	if err == nil {
		err = group.Call(avahiName+".EntryGroup.Commit", 0).Err
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("discovery: avahi: %w", err)
	}
	// Avahi drops the entry group when our bus connection goes away.
	return conn, nil
}
