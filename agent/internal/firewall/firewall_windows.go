package firewall

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	localKey  = `SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy`
	policyKey = `SOFTWARE\Policies\Microsoft\WindowsFirewall` // set by an organisation; beats the local one
)

// Read gets the state from the registry.
func Read() (State, error) {
	s := State{Profiles: map[Profile]Settings{}}
	rules, err := readRules(localKey + `\FirewallRules`)
	if err != nil {
		return s, err
	}
	s.Rules = rules
	if more, err := readRules(policyKey + `\FirewallRules`); err == nil {
		s.Rules = append(s.Rules, more...)
	}
	for p, name := range map[Profile]string{Public: "PublicProfile", Private: "StandardProfile", Domain: "DomainProfile"} {
		get := func(value string, missing uint64) uint64 {
			for _, key := range []string{policyKey, localKey} {
				if k, err := registry.OpenKey(registry.LOCAL_MACHINE, key+`\`+name, registry.QUERY_VALUE); err == nil {
					v, _, err := k.GetIntegerValue(value)
					k.Close()
					if err == nil {
						return v
					}
				}
			}
			return missing
		}
		s.Profiles[p] = Settings{
			Off:      get("EnableFirewall", 1) == 0,
			BlockAll: get("DoNotAllowExceptions", 0) != 0,
			AllowAll: get("DefaultInboundAction", 1) == 0,
		}
	}
	return s, nil
}

func readRules(key string) ([]string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE)
	if err != nil {
		return nil, err
	}
	defer k.Close()
	names, err := k.ReadValueNames(-1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if v, _, err := k.GetStringValue(n); err == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

// Expand fills in %SystemRoot% and the like.
func Expand(s string) string {
	if e, err := registry.ExpandString(s); err == nil {
		return e
	}
	return s
}

func systemFile(name string) string {
	dir, _ := windows.GetSystemDirectory()
	return filepath.Join(dir, name)
}

func Netsh() string { return systemFile("netsh.exe") }

var ErrRefused = errors.New("permission was not given")

// RunAsAdmin makes Windows ask for permission, and runs the command if it gets it.
// The command goes on by itself after this returns.
func RunAsAdmin(args string) error {
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(systemFile("cmd.exe"))
	arg, err := windows.UTF16PtrFromString(args)
	if err != nil {
		return err
	}
	err = windows.ShellExecute(0, verb, file, arg, nil, windows.SW_HIDE)
	if errors.Is(err, windows.ERROR_CANCELLED) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return ErrRefused
	}
	return err
}
