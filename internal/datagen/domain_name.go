package datagen

import (
	"errors"
	"fmt"
	"strings"
)

// Names follow Microsoft's rules for Active Directory:
// https://learn.microsoft.com/en-us/troubleshoot/windows-server/active-directory/naming-conventions-for-computer-domain-site-ou
// A label is a part of a name between two dots.
const (
	maxLabel       = 63
	minDomainName  = 2
	maxDomainName  = 64 // what the paths in SYSVOL leave room for
	maxNetBIOSName = 15
)

// ParseDomainName returns the DNS name of a domain, without the dot that can end it. A name
// of one label is allowed, as Microsoft only advises against it.
func ParseDomainName(s string) (string, error) {
	name := strings.TrimSuffix(s, ".")
	if len(name) < minDomainName || len(name) > maxDomainName {
		return "", fmt.Errorf("domain name %q must have %d to %d characters", s, minDomainName, maxDomainName)
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if err := checkLabel(label); err != nil {
			return "", fmt.Errorf("domain name %q %w", s, err)
		}
	}
	// RFC 1123, section 2.1: this is what tells a name from an address.
	if last := labels[len(labels)-1]; onlyDigits(last) {
		return "", fmt.Errorf("domain name %q ends in %q, which is a number, as in an IP address", s, last)
	}
	return name, nil
}

// ValidateHostname checks the name of a computer without its domain. Windows allows 15
// characters. We allow what DNS does, as for the machines of the environment, but no name of
// digits only, which Windows does not allow for a computer in a domain.
func ValidateHostname(s string) error {
	if s == "" {
		return errors.New("hostname is empty")
	}
	if err := checkLabel(s); err != nil {
		return fmt.Errorf("hostname %q %w", s, err)
	}
	if onlyDigits(s) {
		return fmt.Errorf("hostname %q has only digits", s)
	}
	return nil
}

func checkLabel(label string) error {
	switch {
	case label == "":
		return errors.New("has an empty part")
	case !onlyNameCharacters(label):
		return errors.New("can have only letters, digits and hyphens, and a domain name dots between its parts")
	case len(label) > maxLabel:
		return fmt.Errorf("has a part that is longer than %d characters", maxLabel)
	case label[0] == '-' || label[len(label)-1] == '-':
		return errors.New("has a part that starts or ends with a hyphen")
	}
	return nil
}

func onlyDigits(s string) bool { return strings.Trim(s, "0123456789") == "" }

func onlyNameCharacters(s string) bool {
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// ValidateDomain checks the type and the names of env's domain, and that a Samba domain has
// no certificate authority.
func ValidateDomain(env *Environment) error {
	if env.DNSSuffix != "" {
		if err := checkDomainName(env.DNSSuffix); err != nil {
			return fmt.Errorf("dns_suffix: %w", err)
		}
	}
	d := env.Domain
	if d == nil {
		return nil
	}
	if d.Type != "" {
		if kind, err := ParseDomainType(string(d.Type)); err != nil {
			return err
		} else if kind != d.Type {
			return fmt.Errorf("domain type must be %q, got %q", kind, d.Type)
		}
	}
	if err := checkDomainName(d.Name); err != nil {
		return err
	}
	if d.ForestName != "" {
		if err := checkDomainName(d.ForestName); err != nil {
			return fmt.Errorf("forest_name: %w", err)
		}
	}
	if n := d.NetBIOSName; len(n) > maxNetBIOSName || !onlyNameCharacters(n) {
		return fmt.Errorf("netbios_name %q must have at most %d characters, only letters, digits and hyphens", n, maxNetBIOSName)
	}
	if d.Type == DomainSamba && d.CA != nil {
		return fmt.Errorf("the samba domain %q has the certificate authority %q, but Samba has none", d.Name, d.CA.CommonName)
	}
	return nil
}

// checkDomainName is ParseDomainName for a name that other names are made from already.
func checkDomainName(name string) error {
	parsed, err := ParseDomainName(name)
	if err == nil && parsed != name {
		err = fmt.Errorf("domain name %q ends with a dot", name)
	}
	return err
}
