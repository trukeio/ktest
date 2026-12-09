//go:build linux

package main

import (
	"net/http"

	"github.com/trukeio/ktest/access"
)

// Who may reach the daemon, and how they prove it, is package access: the
// names here are the daemon's own words for it, kept so that the control
// plane reads as it always has.
type (
	caller = access.Caller
	role   = access.Role
)

const (
	roleView    = access.View
	roleOperate = access.Operate
)

func callerOf(r *http.Request) caller                    { return access.CallerOf(r) }
func withCaller(r *http.Request, c caller) *http.Request { return access.WithCaller(r, c) }
