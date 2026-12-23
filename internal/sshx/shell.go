package sshx

import (
	"context"
	"io"

	"golang.org/x/crypto/ssh"
)

// Shell is an interactive login shell with a terminal. Nothing is forwarded to
// it: no agent, no ports and no environment.
type Shell struct {
	s   *ssh.Session
	In  io.WriteCloser
	Out io.Reader
}

// Shell starts the user's login shell. If ctx ends before it has started, the
// whole connection is closed.
func (c *Client) Shell(ctx context.Context, cols, rows int) (*Shell, error) {
	stop := context.AfterFunc(ctx, func() { c.c.Close() })
	defer stop()
	s, err := c.c.NewSession()
	if err != nil {
		return nil, err
	}
	sh := &Shell{s: s}
	if sh.In, err = s.StdinPipe(); err == nil {
		sh.Out, err = s.StdoutPipe()
	}
	if err == nil {
		err = s.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{})
	}
	if err == nil {
		err = s.Shell()
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return sh, nil
}

// Resize tells the shell the terminal's new size.
func (s *Shell) Resize(cols, rows int) error { return s.s.WindowChange(rows, cols) }
