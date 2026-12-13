# YACM test lab

End-to-end tests of YACM against a small network in containers: jump host
chains, a fabric of Linux routers, Linux servers and the YACM demo device. One
command builds the lab, runs the tests and removes the lab again.

```
host --mgmt-- bastion1 -- bastion2 -- edge1 --+-- spine1 --+-- leaf1 -- srv-sftp
host --mgmt-- bastion-locked -------- edge2 --+-- spine2 --+-- leaf2 -- srv-web
                                                           +-- leaf3 -- srv-kbd
                                                           +-- leaf4 -- srv-legacy, ios1
```

Only the two bastions are reachable from the host (172.30.0.11 and .12).
Everything else has no management address and is reached through them, as
in a real network.

| Node | What it is | Used for |
| --- | --- | --- |
| bastion1, bastion2 | OpenSSH, `GatewayPorts clientspecified` | two-hop jump chain, file server tunnel |
| bastion-locked | OpenSSH, `GatewayPorts no`, modern algorithms only | YACM explains why a file server tunnel cannot work |
| edge1, edge2, spine1, spine2, leaf1–4 | Linux routers with static routes, OpenSSH | sessions through the jump chain, many sessions at once, Type to many |
| srv-sftp | OpenSSH with SFTP | file browser, large transfers, tunnels (-L, -D, -R) |
| srv-web | internal web server on port 80 | reached only through tunnels and the SOCKS/HTTP proxy |
| srv-kbd | keyboard-interactive only | keyboard-interactive login |
| srv-legacy | old algorithms only (group1/14-sha1, ssh-rsa, CBC) | algorithm profiles |
| ios1 | the YACM demo device (IOS-like, SCP only, telnet) | Cisco path: `dir`, `verify /md5`, SCP; telnet through jump hosts |

Logins: `lab` / `lab` everywhere, `admin` / `cisco123` on ios1.

## Running it

Docker Engine and Containerlab. Then, in the repository:

```sh
make -C testlab/clab e2e                  # build, start, test, stop
make -C testlab/clab e2e TESTS=TestLabTunnels   # only some tests
```

The whole run takes a few minutes. Test output is in
`testlab/clab/.work/e2e.log`, container logs in `testlab/clab/.work/logs/`.

To click through the lab in YACM:

```sh
make -C testlab/clab up          # start it and wait until it is ready
make -C testlab/clab lab-file    # write testlab/clab/testlab.yacm
# YACM: import testlab.yacm (export password lab-export-pw)
make -C testlab/clab down
```

`testlab.yacm` has a group per topic: jump hosts, the fabric (through
bastion1 → bastion2), servers (srv-sftp has an -L tunnel to srv-web on
127.0.0.1:18080 and a SOCKS/HTTP proxy on 127.0.0.1:11080; tunnels from a
file arrive switched off, start them in Tunnels), sessions behind the locked
bastion, ios1 over telnet and a group that connects through the SOCKS proxy
(a proxy from a file is left out on import: set SOCKS5 127.0.0.1:11080 in
that group's settings).

The topology is written by `testlab/clab/topology.py`; change that and run
it, not the YAML file.

## Automatic runs

The Lab workflow (`.github/workflows/lab.yml`) runs it on a GitHub runner on
every push to `main` that changes more than documentation, and on demand
(Actions > Lab > Run workflow). Never for pull requests.

## Troubleshooting

- `wait-ready.sh` waits up to 5 minutes for sshd and the routes.
- A lab left over from an interrupted run: `make -C testlab/clab down`.
- Every link runs at MTU 1500 (`topology.py` sets it), as in a real network,
  instead of Containerlab's default of 9500.
