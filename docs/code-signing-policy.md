# Code signing policy

This page says how YACM release packages are signed, who may change the code
and approve a signed release, and what YACM sends over the network.

## Windows

`YACM.exe` in `yacm-*-windows-x64.zip` and `yacm-*-windows-arm64.zip`, and
`yacm-demo-device.exe` in `yacm-demo-device-*-windows.zip`, are signed with the
maintainer's Certum Open Source Code Signing certificate (issued by Certum
Code Signing 2021 CA) and timestamped by Certum. Releases up to 1.3.1 are not
signed. Only files built from this repository are signed.

The private key stays in Certum's SimplySign cloud service. The release
workflow signs in its job "Sign the Windows packages", which uses the
environment `release` (only the maintainer can approve it), on the commit of
`main` the release is built from (`build/windows/sign.ps1`). The zips are
signed before their checksums, software bill of materials and build
provenance are made, so those cover the signed files.

To check a file: Properties > Digital Signatures, or in PowerShell
`Get-AuthenticodeSignature YACM.exe` (status Valid, a signer whose name
starts with "Open Source Developer", issued by Certum Code Signing 2021 CA).
The current certificate has the SHA-1 thumbprint
`01B8992549323A83AB44DDDB6423E2C8898E5935` and is valid until 29 December
2027.

The Microsoft Store package is signed by Microsoft.

## macOS

The app and the demo device are signed with the project's Apple Developer ID
certificate and notarised by Apple.

## Linux

The package repository `pkg.yacm.app` (apt and dnf) is signed with the
project's OpenPGP key "YACM packages <support@yacm.app>", fingerprint
`9C9A 2975 7D17 AFD5 51B6  0BFB 1FA9 9EB2 609B DAAF`. The repository index
and every `.rpm` package are signed with it; apt checks the `.deb` packages
through the signed index. The `.deb` and `.rpm` packages bring the key with
them (`/usr/share/keyrings/yacm-packages.asc`,
`/etc/pki/rpm-gpg/RPM-GPG-KEY-yacm`), and it is published at
<https://pkg.yacm.app/yacm.asc>.

## All systems

Every release is built by GitHub Actions in this repository from a commit on
`main` (`.github/workflows/release.yml`), never on a personal computer. The
release jobs run only after the maintainer approves them. Each release comes
with SHA-256 checksums, a software bill of materials and a build provenance
attestation for every file (`gh attestation verify <file> --repo yacm-app/yacm`;
for releases up to 0.9.2, built before the project moved to the yacm-app
organisation, `--repo icavar/yacm`).

## Team roles

| Role | Who |
|---|---|
| Committers (may change the code without further review) | [icavar](https://github.com/icavar) |
| Reviewers (review every change from other contributors) | [icavar](https://github.com/icavar) |
| Approvers (approve every signing request and release) | [icavar](https://github.com/icavar) |

Contributions from others come as pull requests and are reviewed before they
are merged ([CONTRIBUTING.md](../CONTRIBUTING.md)). All team members use
multi-factor authentication for GitHub and Certum.

## Privacy

This program will not transfer any information to other networked systems
unless specifically requested by the user or the person installing or
operating it. YACM connects only to the devices, jump hosts, proxies and
services (such as NetBox) that the user configures. The update check is off
unless the user switches it on; it then asks GitHub for the list of releases
and sends nothing else. When the Linux `.deb` or `.rpm` package is installed,
the system's package manager (apt or dnf) asks `pkg.yacm.app` for updates
together with the other repositories. See [SECURITY.md](../SECURITY.md).
