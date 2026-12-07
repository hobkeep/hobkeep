package engine

import "errors"

// EnvSocketGroup names the group whose members may use the engine socket.
// Set only by the system service unit.
const EnvSocketGroup = "HOBKEEP_SOCKET_GROUP"

// errNoPeerCred means the platform gives no peer credentials; the socket
// directory's permissions are then the only check.
var errNoPeerCred = errors.New("peer credentials not available on this platform")
