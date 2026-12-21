//go:build darwin

package winsys

// KeepBackdropActive is a no-op on macOS because MyGo's SetActiveAppearance
// natively keeps AppKit visual-effect vibrancy active when unfocused.
func KeepBackdropActive(_ uintptr) {}
