//go:build !linux

package owner

// System refuses to answer on platforms without /proc.
//
// It exists so the package compiles everywhere and so a caller that reaches it
// gets ErrNoProcFS rather than a scan that found nothing. An empty scan would be
// indistinguishable from "nothing has this file open", which is the one answer
// this project must never produce by accident.
type System struct {
	ProcRoot string
}

func (s System) PIDs() ([]int, error)         { return nil, ErrNoProcFS }
func (s System) Comm(pid int) (string, error) { return "", ErrNoProcFS }
func (s System) FDs(pid int) ([]FD, error)    { return nil, ErrNoProcFS }
func (s System) Namespace() (string, error)   { return "", ErrNoProcFS }
