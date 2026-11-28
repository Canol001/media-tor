# The MEDIA-TOR network

A private network between your devices, built on the official WireGuard library
(wireguard-go).

| Part | Runs on | Job |
|---|---|---|
| Hub | A server every device can reach (your VPS) | Dashboard, join keys, approval, device list, public keys, relay |
| Agent | Each device, including the VPS if you want it on the network | Encrypted tunnel and connection to the others |

Install or upgrade both with `mediator-setup.run`, as described in
[README.md](README.md).

## What it does and does not do yet

Works: joining with a single-use key, approval or removal, key exchange,
encrypted direct connections, a relay for devices that cannot connect
directly, the Devices page, the hub dashboard and the command line.

Not yet:

- Full NAT traversal: some pairs that could connect directly stay on the relay.
- Access rules (all approved devices reach each other) and names (use the
  addresses).
- **Linux only** for the agent. Windows and Android come later.

## Set up a new network

1. On the VPS: `sudo sh mediator-setup.run hub network`, then set the password with
   `sudo runuser -u mtnet -- mediator hub passwd`.
2. Open TCP 8443 and UDP 41820 in the VPS firewall.
3. Open `https://VPS_ADDRESS:8443`. The browser warns because the certificate is
   self-signed: compare its SHA-256 fingerprint with the one shown by
   `sudo journalctl -u mediator-hub`.
4. Create a join key and run this on each device, including the VPS:

   ```bash
   sudo mediator join -server https://VPS_ADDRESS:8443 -key KEY -name NAME
   ```

To make sure other devices try the VPS's public address, put this in
`/etc/default/mediator-agent` and restart `mediator-agent`:

```
MEDIATOR_AGENT_ARGS=-advertise VPS_IP:41820
```

## Managing from a device

In the dashboard, **Allow managing** lets one device add, approve and remove
devices from its Devices page. It cannot give that permission to others. Grant
it only to a device you control: whoever signs in there as the owner, on that
computer or over the private network, can use it.

## Relay

The relay is part of the hub and uses the same port, so it needs no extra
firewall rule. Two devices start on the relay and move to a direct path as soon
as one answers their probes. If the direct path stops answering (about 35
seconds), they go back to the relay without reconnecting.

- Relayed traffic stays encrypted from device to device. The relay sees only
  which device each packet is for.
- It travels over TLS (TCP), so it also works on networks that block UDP, but
  it is slower than a direct path.
- It uses the server's processor and bandwidth, in both directions. Limit it in
  `/etc/default/mediator-hub`, then restart `mediator-hub`:

  ```
  MEDIATOR_HUB_ARGS=-relay-limit 20
  ```

  The number is the total in Mbit/s. `-relay=false` turns the relay off.
- The dashboard shows which devices are ready to use it and how much it has
  forwarded since it started.

## Daily use

```
sudo mediator status     sudo mediator up     sudo mediator down     sudo mediator leave
```

## Troubleshooting

```bash
sudo journalctl -u mediator-agent -n 40 --no-pager
sudo journalctl -u mediator-hub -n 40 --no-pager
```

For WireGuard's own messages, add `-verbose` to `MEDIATOR_AGENT_ARGS` and
restart the agent.

## Security

- Private keys are generated on each device and never leave it.
- Traffic goes directly between devices where it can, and otherwise through the
  relay, which cannot read it.
- Whoever controls the hub controls who is on the network. Protect the VPS and
  the hub password.
- The agent runs as root, limited to managing the network. The web app does not
  run as root; it reaches the agent through a socket that only root and the
  `mediator` group may use.
- Agents keep existing connections when the hub is unreachable. A device removed
  while another is offline is dropped when that one reconnects.

## Development

```
go test ./...
```

| Folder | Contents |
|---|---|
| `network.go` | Commands |
| `internal/mesh/coordinator` | Hub and its dashboard |
| `internal/mesh/agent` | Agent, tunnel and control socket |
| `internal/mesh/relay` | Relay server, client and frame format |
| `internal/mesh/proto` | Messages between them |
| `internal/mesh/*_test.go` | End-to-end tests with real WireGuard |
