//go:build !darwin && !linux

package localapi

// rpcEndpointSettled reports whether a listener that already answered is ready
// for callers. Only a Unix socket has anything more to wait for, and this
// platform has none.
func rpcEndpointSettled(LocalTransport, EndpointDescriptor) bool { return true }
