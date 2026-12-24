package goflare

import "errors"

// Each error reads as a sentence: the person sees it as is in the TUI and the MCP.
var (
	ErrD1NotFound             = errors.New("goflare: the D1 database declared in the plan does not exist")
	ErrBindingWithoutName     = errors.New("goflare: a binding has no name")
	ErrOneDatabaseOneBucket   = errors.New("goflare: a Worker takes one D1 database and one R2 bucket")
	ErrUnknownPermissionGroup = errors.New("goflare: Cloudflare has no permission group with that name")
	ErrNoPersonalKeyring      = errors.New("goflare: no personal keyring to read the Cloudflare bootstrap token from")
	ErrNoRootDir              = errors.New("goflare: no project folder given")
	ErrInvalidVarLine         = errors.New("goflare: a variable line is not KEY=value")
	ErrNoBootstrapToken       = errors.New("goflare: no Cloudflare bootstrap token yet: enter it in the DEPLOY tab (press Enter on its field, paste, Enter)")
	ErrNoAccountVisible       = errors.New("goflare: the bootstrap token sees no Cloudflare account; edit it in Cloudflare and add Account · Account Settings · Read")
	ErrNotOneAccount          = errors.New("goflare: the bootstrap token reaches more than one Cloudflare account; make one limited to a single account")
	ErrBootstrapTokenInactive = errors.New("goflare: Cloudflare rejected the bootstrap token (wrong, revoked or expired)")
	ErrZoneNotFound           = errors.New("goflare: the domain is not a zone of this Cloudflare account")
	ErrNoD1Name               = errors.New("goflare: the plan names no D1 database")
)
