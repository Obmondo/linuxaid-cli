package provisioner

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	api "gitea.obmondo.com/EnableIT/linuxaid-cli/internal/obmondo"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/puppet"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/system"
)

const (
	tmpDir = "/tmp"

	archAmd64 = "amd64"
	archArm64 = "arm64"
)

type Provisioner struct {
	apiClient api.ObmondoClient
	puppet    *puppet.Service
}

// NewService creates a new Puppet installer service. Its install commands run through the puppet
// service's RunLogged.
func NewService(apiClient api.ObmondoClient, puppet *puppet.Service) *Provisioner {
	return &Provisioner{
		apiClient: apiClient,
		puppet:    puppet,
	}
}

func (s *Provisioner) ProvisionPuppet() error {
	switch system.OSRelease("ID") {
	case system.ConstDistributionNameUbuntu, system.ConstDistributionNameDebian:
		if err := s.provisionForDebian(); err != nil {
			return fmt.Errorf("failed to install puppet: %w", err)
		}
	case system.ConstDistributionNameSLES:
		if err := s.provisionForSuse(); err != nil {
			return fmt.Errorf("failed to install puppet: %w", err)
		}
	case system.ConstDistributionNameCentOS, system.ConstDistributionNameRHEL, system.ConstDistributionNameRocky, system.ConstDistributionNameOracleLinux:
		if err := s.provisionForRedHat(); err != nil {
			return fmt.Errorf("failed to install puppet: %w", err)
		}
	case system.ConstDistributionNameTurrisOS:
		if err := s.provisionForTurris(); err != nil {
			return fmt.Errorf("failed to install puppet: %w", err)
		}
	default:
		return errors.New("unknown distribution")
	}

	return nil
}

// provisionForDebian installs puppet-agent on Ubuntu/Debian systems
func (s *Provisioner) provisionForDebian() error {
	if err := system.RequireUbuntuCodeName(); err != nil {
		return err
	}

	codeName := system.OSRelease("UBUNTU_CODENAME")
	if err := s.puppet.RunLogged("apt update"); err != nil {
		return err
	}
	if err := s.puppet.RunLogged("apt install -y iptables"); err != nil {
		return err
	}
	var ubuntuVersion string
	switch codeName {
	case "jammy":
		ubuntuVersion = "ubuntu22.04"
	case "noble":
		ubuntuVersion = "ubuntu24.04"
	case "resolute":
		ubuntuVersion = "ubuntu26.04"
	}

	switch runtime.GOARCH {
	case archAmd64, archArm64:
	default:
		return errors.New("unsupported system architecture")
	}

	fullPuppetVersion := fmt.Sprintf("%s-1+%s", constant.OpenvoxVersion, ubuntuVersion)
	packageName := fmt.Sprintf("openvox-agent_%s_%s.deb", fullPuppetVersion, runtime.GOARCH)
	downloadPath := filepath.Join(tmpDir, packageName)
	url := fmt.Sprintf("https://repos.obmondo.com/openvox/apt/pool/%s/o/openvox-agent/%s",
		constant.PuppetMajorVersion, packageName)
	if err := s.puppet.DownloadAgent(downloadPath, url); err != nil {
		return err
	}

	installCmd := fmt.Sprintf("apt install -y %s", downloadPath)
	if err := s.puppet.RunLogged(installCmd); err != nil {
		return err
	}

	return nil
}

// provisionForRedHat installs puppet-agent on RHEL/CentOS systems
func (s *Provisioner) provisionForRedHat() error {
	if err := s.puppet.RunLogged("yum install -y iptables"); err != nil {
		return err
	}

	majRelease := system.GetMajorRelease()

	runtimeArch := runtime.GOARCH
	switch runtimeArch {
	case archAmd64:
		runtimeArch = "x86_64"
	case archArm64:
		runtimeArch = "aarch64"
	default:
		return errors.New("unsupported system architecture")
	}

	fullPuppetVersion := fmt.Sprintf("%s-1.el%s", constant.OpenvoxVersion, majRelease)
	packageName := fmt.Sprintf("openvox-agent-%s.%s", fullPuppetVersion, runtimeArch)
	downloadPath := filepath.Join(tmpDir, packageName+".rpm")
	url := fmt.Sprintf("https://repos.obmondo.com/openvox/yum/%s/el/%s/%s/%s.rpm",
		constant.PuppetMajorVersion, majRelease, runtimeArch, packageName)

	if err := s.puppet.DownloadAgent(downloadPath, url); err != nil {
		return err
	}

	installCmd := fmt.Sprintf("yum install %s -y", downloadPath)
	if err := s.puppet.RunLogged(installCmd); err != nil {
		return err
	}

	return nil
}

// provisionForSuse installs puppet-agent on SUSE systems
func (s *Provisioner) provisionForSuse() error {
	if err := s.puppet.RunLogged("zypper install -y iptables"); err != nil {
		return err
	}

	majRelease := system.GetMajorRelease()

	runtimeArch := runtime.GOARCH
	switch runtimeArch {
	case archAmd64:
		runtimeArch = "x86_64"
	case archArm64:
		runtimeArch = "aarch64"
	default:
		return errors.New("unsupported system architecture")
	}

	fullPuppetVersion := fmt.Sprintf("%s-1.sles%s", constant.OpenvoxVersion, majRelease)
	packageName := fmt.Sprintf("openvox-agent-%s.%s", fullPuppetVersion, runtimeArch)
	downloadPath := filepath.Join(tmpDir, packageName+".rpm")
	url := fmt.Sprintf("https://repos.obmondo.com/openvox/sles/%s/%s/%s/%s.rpm",
		constant.PuppetMajorVersion, majRelease, runtimeArch, packageName)

	if err := s.puppet.DownloadAgent(downloadPath, url); err != nil {
		return err
	}

	installCmd := fmt.Sprintf("rpm -ivh %s", downloadPath)
	if err := s.puppet.RunLogged(installCmd); err != nil {
		return err
	}

	return nil
}

// turrisInstallCommands returns the commands that install puppet via gem on TurrisOS. openfact is
// named explicitly because openvox alone pulls in a release meant for the next openvox series, see
// constant.OpenfactVersion. They are safe to run again on a router that already has all of it.
func turrisInstallCommands() []string {
	return []string{
		"opkg update",
		"opkg install ruby ruby-stdlib ruby-dev ruby-gems",
		fmt.Sprintf("gem install --no-document openfact:%s openvox:%s", constant.OpenfactVersion, constant.OpenvoxVersion),
	}
}

// provisionForTurris installs puppet via gem on TurrisOS
func (s *Provisioner) provisionForTurris() error {
	for _, command := range turrisInstallCommands() {
		if err := s.puppet.RunLogged(command); err != nil {
			return err
		}
	}

	return nil
}

// RepairTurrisPuppet reinstalls puppet on TurrisOS if it no longer starts, and does nothing on other
// distributions. Gems are installed per Ruby minor version (/usr/lib/ruby/gems/3.3), so a TurrisOS
// update that brings a new Ruby leaves openvox and openfact behind. Only a broken puppet is
// touched, so a version that LinuxAid has since upgraded to is never rolled back. The commands run
// locally rather than through RunLogged, which reports a failure as a failed installation.
func RepairTurrisPuppet(runner shell.Runner) error {
	if system.OSRelease("ID") != system.ConstDistributionNameTurrisOS {
		return nil
	}

	if runner.Quiet("puppet --version").Succeeded() {
		return nil
	}

	slog.Warn("puppet does not start, reinstalling it")
	for _, command := range turrisInstallCommands() {
		if result := runner.Run(command); !result.Succeeded() {
			return fmt.Errorf("%q failed with exit status %d: %w", command, result.ExitCode, result.Err)
		}
	}

	return nil
}
