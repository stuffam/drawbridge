---
title: Global IPv6
---

Normally your clients share the host's public IPv6 address, the way devices at home share one IPv4
address. With **Global IPv6** on, each client gets a public IPv6 address of its own. It's off until
you turn it on, and it needs no change on your router.

With an address of its own:

- Websites see the client's address, not the host's.
- The client's device can prefer IPv6. Many devices choose IPv4 when all they have is a private
  IPv6 address.
- You can let other devices open connections to a client, one client at a time.

The addresses are borrowed from your home network's own range, and the host answers for them there.
A client keeps its private VPN addresses too, so its DNS server and the web UI stay where they were.

## What You Need

- **A VPN with IPv6.** The **Addressing** card in Settings shows an IPv6 subnet.
- **Public IPv6 at home.** The host's network connection needs a public address in a `/64`, which is
  the size a home network usually gets. `ip -6 addr show scope global` on the host shows it: look
  for an address that starts with `2` or `3`, ends in `/64`, and isn't marked `temporary` or
  `deprecated`. It has to be on the connection the host reaches the IPv6 internet through, the one
  named after `dev` in `ip -6 route show default`.
- **A prefix that rarely changes.** The prefix is the first half of the address, and your internet
  provider assigns it. If yours changes often, you'll be handing out new configs often, and this
  setting isn't a good fit.

If something is missing, Drawbridge refuses to turn the setting on and says what.

**A public address identifies the device.** A client's address stays the same until your prefix
changes, so the sites it visits can recognize the device by it. Without this setting, all your
clients look like the host. Leave it off if that matters more to you than what it gives.

## Turning It On

1. Open **Settings**, check **Global IPv6** in the **Tunnel** card, and press **Save Settings**. Or
   run this on the host:

    ```bash
    sudo drawbridge server set --global-ipv6=true
    ```

2. Give each client its new config: open its page, show the QR code or download the config again,
   and import it on the device. A client that already had a config shows as **outdated** until you
   do. It keeps working in the meantime, sharing the host's address as before.
3. On the device, visit a site such as test-ipv6.com. It should show the address on the client's
   page, next to **Global IPv6**.

`sudo drawbridge doctor` checks what the setting depends on. See
[Diagnostic Tools](diagnostics.md#what-is-checked).

## Letting Connections In

Nothing outside the VPN can open a connection to a client's public address until you allow it, and
that includes the devices on your home network. The block and the switch cover the public address
only, not the client's private VPN addresses, which work as they did before. To allow connections,
open the client's page and check **Allow Inbound Connections**, or run:

```bash
sudo drawbridge client inbound laptop allow
```

- **It opens every port.** Anyone on the internet can then try to connect, so the device's own
  firewall has to protect it.
- **Your router may still block connections from the internet.** Most home routers do. Allow them
  in the router's IPv6 firewall, for the client's address and only the ports you need.
- **Blocking again stops new connections.** Uncheck the box, or use `block` in place of `allow`.
  Connections that are already open last until they end. Pausing the client cuts them while it's
  paused, but one that was open can continue if you resume the client soon after.
- **Only the client's current address can be reached.** A device that still has a config from before
  your prefix changed can't accept connections until it has the new one.

Connections between clients follow **Client isolation**, not this switch.

**The block depends on the host's firewall rules staying in place.** If something else removes
Drawbridge's rules, clients you haven't allowed accept connections too, until the rules are back.
Restarting the host's `nftables` service does this on Debian, because its standard configuration
clears every rule first. The web UI's service, `drawbridge.service`, puts the rules back within 30
seconds, but not while it's stopped. A connection opened in the meantime lasts until it ends. So:

- Keep `drawbridge.service` running, even if you rarely open the web UI.
- If you restart `nftables` while it's stopped, restart the tunnel right after, which puts the rules
  back. Connected clients drop out for a moment.

    ```bash
    sudo systemctl restart drawbridge-tunnel.service
    ```

## When Your Prefix Changes

If your provider gives you a new prefix, Drawbridge waits until the old one has been gone, and the
new one there, for 5 minutes. Then it moves every client's address to the new prefix, and records
"Adopted a new IPv6 prefix" in the [log](logs.md). Clients that were handed a config show as
**outdated** again, so give each one its new config.

Until a client has it, its old config keeps working: its IPv6 traffic shares the host's address, and
nothing outside the VPN can open a connection to its old public address. Drawbridge remembers 8
former prefixes. A client whose config is older than that loses IPv6 until it has a new one, but its
IPv4 still works.

If your provider goes back to a prefix you had before, clients get the same addresses they had
under it.

## Turning It Off

Uncheck **Global IPv6** in Settings, or run `sudo drawbridge server set --global-ipv6=false`.
Clients go back to sharing the host's address, and nothing outside the VPN can open a connection to
the public addresses they had. The configs you handed out keep working. A client that got its config
while the setting was on shows as **outdated** until you give it a new one. If you turn the setting
on again under the same prefix, every client gets its old address back.

Drawbridge remembers which clients you allowed connections to. When you turn the setting on again,
they're allowed again. If that isn't what you want, uncheck **Allow Inbound Connections** on their
pages, where it still shows for those clients while the setting is off.

## If It Doesn't Work

- **The site shows the host's address.** The device probably has its old config. Import the new one.
  If it has, run `sudo drawbridge doctor`: when the host has no usable address in the prefix,
  clients share its address until that's put right.
- **IPv6 stopped working, but IPv4 is fine.** Run the doctor, and check that the host itself has
  IPv6: `ping -6 example.com`.
- **The doctor passes and the host has IPv6, but clients with their new config don't.** Your network
  may allow each device only its own addresses. A switch, a Wi-Fi access point, or a provider can do
  that, and Drawbridge can't detect it. Turn Global IPv6 off: clients share the host's address
  again, and their configs keep working.
- **Nobody can connect to a client you allowed.** Check that the device is connected with its newest
  config, then its own firewall, then your router's.
