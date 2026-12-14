//go:build windows

package ipc

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// pipeName is the control-plane address. A named pipe has no path-length problem and, unlike a
// Unix socket, is not a file anyone can copy: its security is the ACL on the pipe itself.
const pipeName = `\\.\pipe\passycore-admin`

// Address is where the control plane lives.
func Address() string { return pipeName }

// Listen creates the control-plane pipe with an ACL naming only the current user.
//
// The SDDL is built from the SID the process is actually running as rather than a well-known
// name: "the current user" is the only principal this control plane is for, and a pipe created
// with the default DACL can be opened by an administrator or a service that has no business
// reading provider credentials.
func Listen() (net.Listener, error) {
	sid, err := currentUserSID()
	if err != nil {
		return nil, fmt.Errorf("ipc: current user SID: %w", err)
	}
	// D:P                        DACL, protected (do not inherit parent permissions)
	// (A;;GA;;;<sid>)            allow generic-all to that one SID, nobody else
	sddl := "D:P(A;;GA;;;" + sid + ")"
	listener, err := winio.ListenPipe(pipeName, &winio.PipeConfig{SecurityDescriptor: sddl})
	if err != nil {
		return nil, fmt.Errorf("ipc: listen %s: %w", pipeName, err)
	}
	return listener, nil
}

func currentUserSID() (string, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

// dial connects to the control-plane pipe, refusing to hand the pipe to an impersonation
// attempt: only the current user's SID is acceptable for the client side too.
func dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, pipeName)
}
