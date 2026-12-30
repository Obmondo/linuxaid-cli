package system

import (
	"errors"
	"fmt"
	"sync"

	"github.com/joho/godotenv"
)

const osReleasePath = "/etc/os-release"

// The fields of /etc/os-release, read once. They are kept out of the process environment on
// purpose: os-release defines generic names such as VERSION and NAME, and every command this
// process runs (apt, yum, and the package scripts they call) would otherwise inherit them. The
// gitlab-ce postinst, for one, takes VERSION as the migration target and fails with
// "Invalid format of target version: VERSION=24.04.5 LTS (Noble Numbat)".
var (
	osReleaseOnce   sync.Once
	osReleaseFields map[string]string
	errOSRelease    error
)

// LoadOSRelease reads /etc/os-release. Later calls return the result of the first read.
func LoadOSRelease() error {
	osReleaseOnce.Do(func() {
		osReleaseFields, errOSRelease = godotenv.Read(osReleasePath)
		if errOSRelease != nil {
			errOSRelease = fmt.Errorf("could not load %s: %w", osReleasePath, errOSRelease)
		}
	})

	return errOSRelease
}

// OSRelease returns a field of /etc/os-release, such as ID or VERSION_ID, or "" when the field
// is not set or the file cannot be read.
func OSRelease(key string) string {
	value, _ := LookupOSRelease(key)
	return value
}

// LookupOSRelease returns a field of /etc/os-release and whether it is set.
func LookupOSRelease(key string) (string, bool) {
	if err := LoadOSRelease(); err != nil {
		return "", false
	}

	value, ok := osReleaseFields[key]

	return value, ok
}

// SetOSReleaseForTest replaces the os-release fields until the test ends.
func SetOSReleaseForTest(t interface{ Cleanup(func()) }, fields map[string]string) {
	_ = LoadOSRelease()
	saved, savedErr := osReleaseFields, errOSRelease
	osReleaseFields, errOSRelease = fields, nil

	t.Cleanup(func() { osReleaseFields, errOSRelease = saved, savedErr })
}

// requireOSRelease reports a missing os-release field as an error rather than terminating: the
// caller decides whether a missing field is fatal for what it is doing.
func requireOSRelease(name string) error {
	if _, ok := LookupOSRelease(name); !ok {
		return fmt.Errorf("%s not set in %s", name, osReleasePath)
	}

	return nil
}

func RequireOSName() error {
	return requireOSRelease("NAME")
}

func RequireOSVersion() error {
	return requireOSRelease("VERSION")
}

func RequireUbuntuCodeName() error {
	return requireOSRelease("UBUNTU_CODENAME")
}

var errNotRoot = errors.New("this command needs to be run as the root user")
