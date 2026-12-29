package store

import (
	"fmt"
	"strconv"
	"strings"
)

// ParsePort accepts decimal service ports from 1 to 65535.
func ParsePort(s string) (uint16, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 16)
	if err != nil || v == 0 {
		return 0, &ValidationError{Field: "port", Message: fmt.Sprintf("invalid port %q", s)}
	}
	return uint16(v), nil
}

// ParsePortOrZero permits ephemeral local listeners.
func ParsePortOrZero(s string) (uint16, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 16)
	if err != nil {
		return 0, &ValidationError{Field: "port", Message: fmt.Sprintf("invalid port %q", s)}
	}
	return uint16(v), nil
}

// ParsePortsCSV ignores empty entries and rejects invalid service ports.
func ParsePortsCSV(csv string) ([]uint16, error) {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil, nil
	}
	var out []uint16
	for _, item := range strings.Split(csv, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		p, err := ParsePort(item)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// ValidationError identifies a rejected field before a state change.
type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Message }

// ValidatePorts checks already decoded peer port lists.
func ValidatePorts(ports []uint16) error {
	for _, port := range ports {
		if port == 0 {
			return &ValidationError{Field: "allowed_ports", Message: "allowed_ports cannot contain port 0"}
		}
	}
	return nil
}
