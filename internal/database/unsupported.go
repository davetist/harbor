//go:build !darwin && !linux

package database

import "os"

// Fail closed where the native writer locks have not been qualified.
func FindTools() (Tools, error)                   { return Tools{}, invalid }
func ExcludeClients(string) (*ClientGuard, error) { return nil, invalid }
func SingleLink(os.FileInfo) bool                 { return false }
func deadPID(int) bool                            { return false }
