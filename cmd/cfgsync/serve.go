package main

import "github.com/rohanthewiz/cfgsync/internal/web"

// cmdServe runs the local web app. It is named serve, not ui, because that
// is what it does: it listens until stopped, prints its address, and leaves
// opening a browser to --open. See internal/web for who may connect.
func cmdServe(args []string) error {
	fs, repoFlag := newFlagSet("serve")
	port := fs.Int("port", web.DefaultPort, "`port` to listen on, on 127.0.0.1 only")
	open := fs.Bool("open", false, "open the browser once listening")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return web.Run(web.Options{Port: *port, RepoFlag: *repoFlag, Open: *open})
}
