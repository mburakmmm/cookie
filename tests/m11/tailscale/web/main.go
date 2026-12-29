// web DIR ADDR...: serves a directory (BusyBox's static build has no httpd).
// web once ADDR: waits for one connection.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
)

func main() {
	if os.Args[1] == "once" { // returns when somebody has asked
		l, e := net.Listen("tcp", os.Args[2])
		if e == nil {
			_, e = l.Accept()
		}
		if e != nil {
			fmt.Println(e)
		}
		return
	}
	end := make(chan error)
	for _, a := range os.Args[2:] {
		go func() { end <- http.ListenAndServe(a, http.FileServer(http.Dir(os.Args[1]))) }()
	}
	fmt.Println(<-end)
	os.Exit(1)
}
