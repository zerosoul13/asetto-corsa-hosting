package reachability

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// ParseServerConfig reads the game server ports from an Assetto Corsa server
// configuration file.
func ParseServerConfig(r io.Reader) (Ports, error) {
	ports := Ports{TCP: 9600, UDP: 9600, HTTP: 8081}
	scanner := bufio.NewScanner(r)
	inServerSection := false
	foundServerSection := false
	firstLine := true

	for scanner.Scan() {
		line := scanner.Text()
		if firstLine {
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
			firstLine = false
		}
		line = strings.TrimSuffix(line, "\r")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}

		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section := strings.TrimSpace(line[1 : len(line)-1])
			inServerSection = strings.EqualFold(section, "SERVER")
			foundServerSection = foundServerSection || inServerSection
			continue
		}

		if !inServerSection {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)

		var destination *int
		switch {
		case strings.EqualFold(key, "TCP_PORT"):
			destination = &ports.TCP
		case strings.EqualFold(key, "UDP_PORT"):
			destination = &ports.UDP
		case strings.EqualFold(key, "HTTP_PORT"):
			destination = &ports.HTTP
		default:
			continue
		}

		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return Ports{}, fmt.Errorf("invalid %s %q: must be an integer in 1..65535", strings.ToUpper(key), value)
		}
		*destination = port
	}
	if err := scanner.Err(); err != nil {
		return Ports{}, fmt.Errorf("read server config: %w", err)
	}
	if !foundServerSection {
		return Ports{}, fmt.Errorf("server config has no [SERVER] section")
	}
	return ports, nil
}

// LoadServerConfig opens path and parses its Assetto Corsa server config.
func LoadServerConfig(path string) (Ports, error) {
	file, err := os.Open(path) //nolint:gosec // G304: path is operator-supplied server configuration, not an untrusted variable used outside the CLI.
	if err != nil {
		return Ports{}, fmt.Errorf("open server config %q: %w", path, err)
	}
	defer file.Close()

	ports, err := ParseServerConfig(file)
	if err != nil {
		return Ports{}, fmt.Errorf("parse server config %q: %w", path, err)
	}
	return ports, nil
}
