# Setting Up OBS

This page shows how to stream from OBS through the relay. Everything is set in OBS's own settings window. No scenes, sources, encoders or profiles need to change.

The same steps are shown on the dashboard under **Connections**, in the **Getting Started** card, with your own address filled in.

## Before You Start

- OBS 32.2 or newer.
- You can sign in to the relay's dashboard (see [Dashboard And Dock](dashboard.md)).
- Your Twitch account is connected on the **Connections** tab (see [Twitch Setup](twitch-setup.md)). The relay needs it to read your stream key when the broadcast starts.

## Streaming with Enhanced Broadcasting

This is the setup the **Connections** tab shows when the channel uses Twitch Enhanced Broadcasting. OBS keeps talking to Twitch for its encoder configuration every time you start streaming, and the relay passes on what OBS sends, with the fallback behind it. See [Twitch Enhanced Broadcasting](twitch-enhanced-broadcasting.md) for the background.

1. In OBS, open **Settings**, then **Stream**. Set **Service** to **Twitch** and click **Connect Account**.
2. Set **Server** to **Specify Custom Server...** and paste your address into the box that appears. Copy it from **Connections**, **Getting Started** (step 2). It is the relay's address with your relay key as the path, for example:

   ```text
   rtmps://relay.example.net:<port>/app/<your relay key>
   ```

   The address is blurred on the dashboard until you click it. Treat it like a password: it contains your relay key.
3. In the same window, enable **Enhanced Broadcasting**.
4. Open **Settings**, then **Output**. Set **Output Mode** to **Advanced**, open the **Streaming** tab and enable **Twitch VOD Track**.
5. Click **Start Streaming**. The first time, OBS says it failed to connect. See [Approving A New Address](#approving-a-new-address) below, approve the address and click **Start Streaming** again.

### Plain RTMP Instead

A channel that does not use Enhanced Broadcasting shows a different list. The relay then receives an ordinary RTMP stream.

1. In OBS, open **Settings**, then **Stream**. Set **Service** to **Custom**.
2. Paste the **Server** shown in **Getting Started**.
3. Paste the **Stream Key** shown in **Getting Started**. This is your relay key, not your Twitch stream key.
4. Click **Start Streaming** and approve the address the first time.

Which list you see depends on the channel's `output.enhanced_broadcasting` setting, which the relay operator sets.

## Approving a New Address

The relay key sits in the address that OBS shows in its settings window and writes to its log. A screenshot or a shared log can reveal it. A key alone is therefore not enough: a connection from an address you have not approved is refused.

- The first time OBS connects from a new address, OBS reports that it failed to connect.
- The address appears as a request in **Getting Started** on the **Connections** tab, shown as "Asked" with how long ago. The dashboard also shows an alert, and the OBS dock shows a **New OBS connection** prompt with **Approve** and **Deny** buttons.
- Click **Approve**. Then click **Start Streaming** in OBS again.
- An approved address stays approved for 30 days after its last use. Each use renews it.

```mermaid
sequenceDiagram
    participant O as OBS
    participant R as Relay
    participant D as Dashboard
    participant T as Twitch
    O->>R: Start Streaming with the relay key
    R-->>O: Refused, the address is new
    R->>D: Address shown as a request
    D->>R: Approve
    O->>R: Start Streaming again
    R-->>O: Accepted
    R->>T: Broadcast starts
```

The last step happens by itself when **Start With OBS** is on, which is the default. Otherwise press **Start Stream** on the dashboard. See [Dashboard And Dock](dashboard.md).

Things to know:

| Topic | Behavior |
|---|---|
| Per channel | Each channel has its own key and its own list, so two people in one home do not interfere with each other. |
| Limits | Up to 5 approved addresses and 5 waiting requests per channel. A new request pushes out the oldest waiting one. |
| Waiting requests | A request is kept for 24 hours after its last attempt. |
| IPv6 | Addresses are compared by their /64 network, because the rest of an IPv6 address changes between connections on most networks. |
| Removing | **Remove** on an approved address, or **Deny** on a request, takes it away at once. |
| Turning it off | The relay operator can set `ingest.require_address_approval` to `false`. It is `true` by default. See [Deployment](deployment.md). |

## The Relay Key

Your relay key is what OBS connects with. It is unrelated to your Twitch stream key, which never leaves the relay and is never shown. **Reset**, next to the address (or the Stream Key in the plain RTMP list), makes a new key and the old one stops working at once. After a reset, paste the new address into OBS.

## The OBS Dock

The dock puts the relay's controls inside OBS: status, **Start Stream** and **Stop Stream** with confirmation, the bitrate, **Add Time**, and the prompt to approve a new address.

1. In **Getting Started** on the **Connections** tab, copy the dock link (the last step, marked Optional). It is blurred until you click it.
2. In OBS, open **Docks**, then **Custom Browser Docks**.
3. Add a dock with any name and paste the link as its URL.

The dock link signs in with limited rights, so the dock never needs a Twitch login. **Reset**, next to the link, makes a new link and the old one stops working. Details are in [Dashboard And Dock](dashboard.md).

## What Happens When OBS Stops

| What you do or what happens | What the relay does |
|---|---|
| You click **Stop Streaming** in OBS | The video already buffered goes out, then the broadcast ends. The fallback does not play. |
| OBS stops while the relay is still connecting or reconnecting to Twitch | The broadcast ends at once, since nothing is buffered. |
| OBS crashes, freezes, loses its connection or the PC restarts | The broadcast continues on the fallback and returns to OBS when it is stable again. See [Fallbacks](fallbacks.md). |
| You click **Stop Stream** on the dashboard while OBS keeps streaming | The broadcast ends and OBS stays connected. No new broadcast starts until OBS connects again. |

The relay tells a deliberate stop from a lost connection by the end-of-stream message OBS sends when you press **Stop Streaming**.

With **Start With OBS** on (the default), **Start Streaming** in OBS also starts the broadcast once the stream is usable. The relay tries once per OBS connection and keeps trying for up to 90 seconds while the fallback is being prepared. The mode is the one in force: a private Twitch test while **Test Broadcast** is on, otherwise live.

## Input Limit

OBS may send at most 20 Mbps. The relay averages the input over five seconds. If the average is above 20 Mbps, the relay disconnects OBS and the dashboard says so ("OBS was disconnected: it sent ... Mbps and the limit is 20 Mbps"). The limit cannot be raised. Lower the bitrate in OBS and start streaming again.

## Going Back to Streaming Directly to Twitch

Your direct setup is the way back. Nothing on the relay needs to change.

1. Click **Stop Streaming** in OBS. Switching while a broadcast is live interrupts it.
2. Open **Settings**, then **Stream**.
3. Set **Server** back to the automatic Twitch server (or switch the Service back to your previous setting).
4. Click **Start Streaming**.

## First Connection Checklist

- The Fallback needs the relay to know your encoder settings. It learns them from your first OBS connection, which takes about two seconds of stream. With no fallback at all, the relay then prepares a black screen by itself. See [Fallbacks](fallbacks.md).
- The dashboard shows "No fallback yet" until a fallback is ready, and the broadcast cannot start without one.

## Related

- [Dashboard And Dock](dashboard.md)
- [Fallbacks](fallbacks.md)
- [Twitch Setup](twitch-setup.md)
- [Architecture](architecture.md)
- [Deployment](deployment.md)
- [Local Development](local-development.md) for trying the relay on one computer
