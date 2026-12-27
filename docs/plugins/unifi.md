# UniFi Network

Jocasta reads the UniFi Network Application over HTTPS. The application can
run on a UniFi OS console, such as a Dream Machine or a Cloud Gateway, or on
your own server. Jocasta finds out which one answers. It reads the connected
clients on every network, the networks with their VLANs, and the gateway,
switches and access points. It changes nothing in UniFi.

Jocasta reads the API that the web interface uses. Ubiquiti can change this
API in an update. The documented UniFi API does not tell whether you chose
the name of a client or the client asked for it, so Jocasta does not use it.

## Give Jocasta access

Create a separate account for Jocasta that can only view. In UniFi, add an
admin with local access only, and give it view-only permission for Network.
Do not turn on two-factor authentication for it. Then choose one:

- **API key**: sign in to UniFi as an account that can create keys, open
  **Settings → Control Plane → Integrations**, and create a key. UniFi shows
  the key only once. The menu can have a different place in your version. A
  key can do what its account can do.
- **User and password**: use the name and password of the view-only account.
  If your version has no API keys, use this.

Then add the site to Jocasta:

```yaml
plugins:
  unifi:
    gateway:                 # instance name, shown as the source
      enabled: true
      host: "192.0.2.1"
      port: 443              # 8443 for an application without UniFi OS
      api_key: "change-me"   # or JOCASTA_PLUGINS__UNIFI__GATEWAY__API_KEY
      insecure: true         # UniFi serves a self-signed cert unless you install one
```

To use an account instead of a key, replace `api_key` with `user` and
`password`. Test the source with `jocasta plugin run gateway`.

## What Jocasta reads

- **Clients** that are connected now, over a cable or Wi-Fi. The device page
  shows the Wi-Fi network of a client. A client that connected a moment ago
  can have no address yet. Jocasta records it at the next read.
- **Names**. A name that you gave a client in UniFi ranks with a static DHCP
  lease, and the device page shows it as `static lease`. A name that the
  client asked for ranks with a dynamic lease. See
  [How names are chosen](../naming.md).
- **The gateway, switches and access points**, with the names that they have
  in UniFi. Jocasta records the address of the gateway on each network, and
  not its public address.
- **Networks** with their IPv4 subnet, name and VLAN. Jocasta leaves out WAN
  and VPN networks, and networks that you turned off.

Jocasta matches a client to a network by its address. UniFi also names a
network for each client, but that name can be out of date.

The [Topology page](topology.md) does not use UniFi.

## Read another site

An instance reads one site. By default, it reads the site `default`. For a
different site, set `site` to its internal name. This is the name after
`/network/` or `/manage/` in the address of the web interface, and not the
name that the interface shows. To read two sites, add two instances.

## All settings

The [configuration reference](../reference/configuration.md#pluginsunifi)
lists every `plugins.unifi` setting, with its default and allowed values.
