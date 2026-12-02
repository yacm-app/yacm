# Scoop and Chocolatey

Both install the Windows zips of a GitHub release (x64 or ARM64); YACM keeps
its data in the user's folder, so an update keeps the sessions.

After a final release (not a release candidate):

```sh
node build/package-managers.mjs 1.2.0 SHA256SUMS.txt   # the release file
```

## Scoop

The [YACM bucket](https://github.com/yacm-app/scoop-bucket) has its own copy of
the manifest and a workflow that moves it to each new release (checked against
the release's build provenance); nothing to do here.
`scoop/yacm.json` is the same manifest for the
[Extras bucket](https://github.com/ScoopInstaller/Extras), once YACM is known
well enough for it: a package request issue first, then a pull request adding
`bucket/yacm.json` (title `yacm@<version>: Add new manifest`); its bot then
follows new releases (`checkver`, `autoupdate` with the hashes from
`SHA256SUMS.txt`).

## Chocolatey

`chocolatey/` is the package for the
[community repository](https://community.chocolatey.org/packages/yacm). The
script downloads the zip for the computer's architecture, checks its
SHA-256, and adds YACM to the Start menu.

On Windows, with an API key of the yacm-app account on
community.chocolatey.org:

```powershell
cd build\chocolatey
choco pack
choco install yacm --source . -y     # try it
choco push yacm.<version>.nupkg --source https://push.chocolatey.org/ --api-key <key>
```

A new package waits for moderation (automatic checks, then a person),
usually a few days; updates of an approved package go faster.

## AUR (Arch Linux)

`aur/` is the `yacm-bin` package: the Linux tar.gz of a release, with the
menu entry and icons from the tag. The *AUR package* workflow builds it in an
Arch Linux container on every pull request that changes it.

First time, with an account on aur.archlinux.org and an SSH key added there:

```sh
git clone ssh://aur@aur.archlinux.org/yacm-bin.git
cp build/aur/PKGBUILD build/aur/.SRCINFO yacm-bin/
cd yacm-bin && git add PKGBUILD .SRCINFO && git commit -m "yacm-bin 1.2.0" && git push
```

After each release: the script above updates both files; commit and push
them to the AUR the same way.
