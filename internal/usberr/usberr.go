// Package usberr holds the error sentinels shared by the usb package and its OS
// backends, which cannot import usb. The usb package re-exports each one.
package usberr

import "errors"

// Sentinels re-exported by package usb, which documents each one.
var (
	ErrNoDevice      = errors.New("usb: no device (disconnected)")
	ErrTimeout       = errors.New("usb: timed out")
	ErrBusy          = errors.New("usb: resource busy")
	ErrAccess        = errors.New("usb: access denied")
	ErrTransferStall = errors.New("usb: endpoint stalled")
)
