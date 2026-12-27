# jocasta

[![CI](https://github.com/pushkar-anand/jocasta/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/pushkar-anand/jocasta/actions/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/pushkar-anand/jocasta)](https://github.com/pushkar-anand/jocasta/releases/latest)
[![Docs](https://img.shields.io/badge/docs-site-blue)](https://pushkar-anand.github.io/jocasta/)
[![Go](https://img.shields.io/github/go-mod/go-version/pushkar-anand/jocasta)](go.mod)
[![License: AGPL-3.0](https://img.shields.io/github/license/pushkar-anand/jocasta)](LICENSE)

Jocasta keeps an inventory of the devices on your network. It recognises each
device by its hardware address, so a device keeps its label and notes when its
IP changes, and it logs every change it sees. Connect your router and Jocasta
also identifies devices on other VLANs and shows who each device talks to. It
runs as a single binary with a web interface.

> **Pre-1.0 and under active development.** A release can change the
> configuration format, the database schema or the HTTP API with no upgrade
> path. Pin to a version and check the release notes before moving to the next.

![Overview](docs/img/overview.png)

## The problem

The usual ways of listing what is connected have these gaps:

- A device that changes its IP address, or picks a new random Wi-Fi hardware
  address, looks like a new device.
- An ARP scan, the router's lease list and a port scanner each show one slice
  of the network at one moment. None of them remembers.
- A scan from one machine fully identifies devices only on its own segment. On
  a network split into VLANs, most devices show up as an address and nothing
  else.

Jocasta keeps one record of what is on the network and what changed.

## How it works

Jocasta identifies a device by its hardware (MAC) address. An IP address is
treated as a lease the device holds for now, so the label, group and notes you
give a device stay with it when the address changes.

On its own, Jocasta sweeps the networks you list, or the network of the host
if you list none. It takes each device's name from reverse DNS, or asks the
device itself over mDNS, NetBIOS, DNS-SD or SSDP. Connect your router and it
also reads the router's ARP and DHCP tables.
The router sees every segment, so devices a single machine cannot reach still
get a vendor and a name.

New devices, addresses gained or dropped, and hostname changes go into a
change log. Sweeps run on a timer, every five minutes by default, or when you
run one by hand.

If your router exports flow records (NetFlow or IPFIX), Jocasta also records
who each device talks to: other devices, and organisations and countries on
the internet. It stores only hourly totals per device.

## What you get

Some features need a source connected first. The **Needs** column says which.

| Feature | What it does | Needs |
|---|---|---|
| Device inventory | Every device with its addresses, segment, vendor, name, and when it was last seen. Search and filter by group, network or presence. | Nothing. Without the router, only devices on Jocasta's own segment get a hardware address and vendor. |
| Your own labels | Give a device a label, a group and notes, or mark it ignored. Scans never overwrite them. | Nothing |
| Network view | Each segment as its own page with the devices on it. | Nothing. Segment names and VLAN tags come from the router. |
| Change log | What appeared, moved or was renamed, and when, for one device or the whole network. | Nothing |
| Presence | Watch a device to be told when it goes quiet or comes back. Each device's page says since when it has been seen recently, or quiet. | Nothing |
| Open ports | Which TCP ports each device listens on, and when that changed. | Port scanning turned on |
| Traffic | Who each device talks to, on your network and on the internet, over the last day, week or month. Shows devices probing the network, and which of your services the internet reached or tried to reach. | Router flow exports |
| Map | The last hour's traffic as a live tree, from the router out to each network, device and organisation, and a world map of the countries the network talked to. | Router flow exports |
| Topology | The network from the internet down: each switch and access point on its port, and each device on its port or Wi-Fi network, in its VLAN's colour. Each device's page shows the path to it. | A MikroTik or OpenWrt router. Switches and access points read as well show each device's port. |
| API | A JSON API over the same data, for scripts. | Nothing |
| MCP server | An [MCP](https://modelcontextprotocol.io) endpoint, so AI agents such as Claude Code can look up devices, label them, and report what changed. | Turned on in config |
| One binary | An embedded database, no other services to run. | |

Sources supported today:

- **Router tables:** MikroTik RouterOS, read over its REST API, OpenWrt, read
  over ubus, and UniFi Network, read over the API of its web interface. See
  [Plugins](docs/plugins/index.md) and [Topology](docs/plugins/topology.md).
- **Router flow exports:** any router that sends NetFlow v5, v9 or IPFIX. See
  [NetFlow](docs/plugins/netflow.md).
- **DNS query logs:** Technitium DNS Server, Pi-hole v6 and AdGuard Home. See
  [DNS resolvers](docs/plugins/dns.md).

More screenshots: [docs/ui.md](docs/ui.md).

## Quick start

1. Run the container on the host network, so it can read hardware addresses:

   ```bash
   docker run -d --name jocasta --network host \
     -v jocasta-data:/data \
     -e JOCASTA_SERVER__AUTH__COOKIE_SECURE=false \
     ghcr.io/pushkar-anand/jocasta:latest
   ```

   The `COOKIE_SECURE` setting lets you sign in over plain HTTP. Remove it
   when you serve Jocasta over HTTPS.

2. Open `http://<host>:8080`.
3. Create the admin account. The first sweep runs straight away and then
   every five minutes.

Jocasta sweeps the network of the host. To sweep other networks, list them
under `networks` in `jocasta.yaml`.

For the same steps with what to expect after each, see
[Your first inventory](docs/tutorial.md). Every other setting, with its
default, is in [`jocasta.example.yaml`](jocasta.example.yaml). For binaries,
Compose, building from source and reading your router, see
[Install](docs/install.md) and [Plugins](docs/plugins/index.md).

## Documentation

The docs are published at
[pushkar-anand.github.io/jocasta](https://pushkar-anand.github.io/jocasta/),
with a version for each release. They are also published for language
models, as [`llms.txt`](https://pushkar-anand.github.io/jocasta/llms.txt).
The same pages are in [`docs/`](docs/):

- Get started: [Your first inventory](docs/tutorial.md),
  [How Jocasta works](docs/concepts.md), [Install](docs/install.md) and
  [Configure](docs/configuration.md).
- Devices: [label, group and ignore them](docs/devices.md), and how
  [names](docs/naming.md) and [types](docs/classification.md) are chosen.
- [Plugins](docs/plugins/index.md): routers, flow exports and DNS resolvers.
- [Notifications](docs/notifications/index.md): changes sent to your phone,
  a webhook or a chat service.
- Integrations: the [MCP server](docs/integrations/mcp.md) for AI agents, and
  the [JSON API](docs/integrations/api.md).
- Operate: [users and sign-in](docs/operate/users.md),
  [HTTPS](docs/operate/https.md), [back up and upgrade](docs/operate/backup.md)
  and [common problems](docs/operate/troubleshooting.md).
- Reference: [every setting](docs/reference/configuration.md) and
  [the CLI](docs/cli.md). [Tour the web UI](docs/ui.md) shows every page.
- [Development](docs/development.md): building and working on jocasta.

## Help and feedback

Report bugs and ask questions in
[GitHub issues](https://github.com/pushkar-anand/jocasta/issues).

## The name

Jocasta is named after Jocasta Nu, the chief librarian of the Jedi Archives.
She keeps the records of the Jedi. Jocasta keeps the records of the devices on
your network.

> If an item does not appear in Jocasta's records, it does not exist.

## License

Jocasta is released under the [GNU AGPL-3.0](LICENSE).

Jocasta embeds third-party data:

- MAC vendor names from the [IEEE registries](https://standards.ieee.org/products-programs/regauth/)
  and [Wireshark's manufacturer table](https://www.wireshark.org/).
- [IP to ASN data](https://db-ip.com/db/download/ip-to-asn-lite) and
  [IP to Country data](https://db-ip.com/db/download/ip-to-country-lite) by
  [DB-IP](https://db-ip.com), licensed under
  [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
- Country outlines from [Natural Earth](https://www.naturalearthdata.com/),
  in the public domain.
