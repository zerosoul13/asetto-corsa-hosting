//go:build ignore

// freeports prints three free ports for smoke-test.sh, one per line: a port
// free on both TCP and UDP (game), a TCP port (game HTTP), and a loopback TCP
// port (hostd admin screen). Every socket stays open until all three are
// chosen, so the ports differ from each other.
//
// Run it with: go run deploy/linux/freeports.go
package main

import (
	"fmt"
	"net"
	"os"
	"slices"
)

func main() {
	ports, err := freePorts()
	if err != nil {
		fmt.Fprintln(os.Stderr, "freeports:", err)
		os.Exit(1)
	}
	for _, p := range ports {
		fmt.Println(p)
	}
}

func freePorts() ([]int, error) {
	var held []interface{ Close() error }
	defer func() {
		for _, c := range held {
			_ = c.Close()
		}
	}()

	var ports []int
	for attempts := 0; len(ports) < 2; attempts++ {
		if attempts > 100 {
			return nil, fmt.Errorf("no port free on both TCP and UDP after %d attempts", attempts)
		}
		tcp, err := net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			return nil, err
		}
		held = append(held, tcp)
		port := tcp.Addr().(*net.TCPAddr).Port
		udp, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
		if err != nil {
			continue
		}
		held = append(held, udp)
		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}

	admin, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	held = append(held, admin)
	return append(ports, admin.Addr().(*net.TCPAddr).Port), nil
}
