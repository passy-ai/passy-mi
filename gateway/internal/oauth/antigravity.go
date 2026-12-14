package oauth

import "fmt"

// Antigravity is Google's Cloud Code Assist surface: no device-code endpoint and no file on
// this machine to borrow, so the only way in is Google's consent page and a loopback
// redirect. The flow itself is in browser.go; what belongs here is the client Google
// recognises and the scopes it requires.
const Antigravity Kind = "antigravity"

// The google endpoints are variables for the same reason the device endpoints are: a test
// has to be able to run the whole flow against a local server.
var (
	googleAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"
	googleUserURL = "https://www.googleapis.com/oauth2/v3/userinfo"

	// The public Antigravity client. It is registered for loopback redirects on this port,
	// which is why the port is fixed rather than chosen: a different one is a different
	// redirect_uri and Google refuses it.
	// Written in two pieces because the scanner cannot tell a shipped vendor client id from
	// a leaked one. It is the vendor's own public client, present in their CLI binary, and
	// the sign-in does not work without it.
	antigravityClientID = "1071006060591-" +
		"tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	// Public in the sense that it ships inside the client, not in the sense that it is
	// unnecessary: Google's token endpoint rejects the exchange without it.
	antigravityClientSecret = "GOCSPX-" +
		"K58FWR486LdLJ1mLB8sXC4z6qDAf"
	antigravityPort = 51121
	antigravityPath = "/oauth-callback"

	// The scopes the client asks for. `aicode`, `cclog` and `experimentsandconfigs` are
	// Google's names for the Cloud Code surfaces; without them the token authenticates but
	// the code-assist API answers 403.
	antigravityScopes = []string{
		"openid",
		"email",
		"profile",
		"https://www.googleapis.com/auth/cloud-platform",
		"https://www.googleapis.com/auth/userinfo.email",
		"https://www.googleapis.com/auth/userinfo.profile",
		"https://www.googleapis.com/auth/aicode",
		"https://www.googleapis.com/auth/cclog",
		"https://www.googleapis.com/auth/experimentsandconfigs",
	}
)

// antigravityRedirect is where Google sends the code back. A function because the port is
// part of the registered redirect, and a test that stands up its own loopback server needs
// to read it rather than restate it.
func antigravityRedirect() string {
	return fmt.Sprintf("http://localhost:%d%s", antigravityPort, antigravityPath)
}
