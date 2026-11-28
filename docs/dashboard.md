# Dashboard and Dock

The relay serves two web pages:

- The **dashboard** at `/` is the full control page.
- The **dock** at `/dock` is a small page for OBS's Custom Browser Dock.

Both use the same relay and show the same stream. Open the dashboard from the address the relay operator gives you, for example `https://relay.example.net:<port>/`.

## Signing in

The sign-in page offers **Connect Twitch**. It only proves who you are: it asks Twitch for nothing but your identity. See [Twitch Setup](twitch-setup.md) for the difference between signing in and connecting your stream key.

A relay that has no Twitch sign-in configured shows an **Operator Token** field and a **Sign In** button instead. The operator token is a credential for the relay operator and for scripts. It is not offered when Twitch sign-in is configured.

The **Terms of Service & Privacy** link on the sign-in page and in the footer opens the terms. The footer also shows the version, a link to the project on GitHub, and **Credits**.

## Header

| Item | Meaning |
|---|---|
| Channel list | Appears when you can reach more than one channel. |
| Mode chip | **Live**, **Test Broadcast** or **Local Test**. Hover for what it means. |
| **User View** chip | Appears for admins who switched to the streamer's view. |
| **Offline** chip | Appears only when the page cannot reach the relay. |
| Account menu | Your name and picture, **User View** or **Admin View** (admins only), and **Sign Out**. |

Hovering or focusing a label shows a short explanation. Addresses, keys and links stay blurred until you click them.

## Dashboard Tab

The first tab shows the state of the stream and the controls you use most.

### State and Start or Stop

The large state line shows one of these:

| State | Meaning |
|---|---|
| **Waiting...** | No broadcast is running. The line under it says whether OBS is connected. |
| **Connecting** or **Reconnecting** | The relay is opening the outgoing connection, or reopening it on the same timeline. |
| **Live**, **Test Live** or **Local Test** | The broadcast runs and OBS is passed through. |
| **Fallback** | The fallback video is playing. The line under it says why (OBS disconnected, OBS stalled, OBS falling behind, Too many frames missing, Switched manually). |
| **No Video** | There is neither an input nor a fallback. |

**Start Stream** and **Stop Stream** always ask for confirmation. What the confirmation says depends on the mode: a **Test Broadcast** is private, going live asks "Go live?", and a local test sends nothing to Twitch. The same buttons exist on the dock.

The signal path below shows three boxes: OBS, Relay and Twitch (or the test receiver). OBS shows the video size and frame rate, or a problem (Rejected, Dropping Frames, Falling Behind, Stalled, Not Connected). Relay shows Standing By, Passing OBS Through or Fallback Video. Twitch shows Not Streaming or the outgoing bitrate.

### Add Time

While the broadcast runs on the fallback because OBS is away, a countdown reads "Stream ends in" and the time left, "unless OBS reconnects". When it reaches zero the broadcast ends. **Add Time** starts the countdown again from the full limit, as often as you like. It is also on the dock, so you can use it from a phone. The limit is set on the **Fallback** tab. See [Fallbacks](fallbacks.md).

### Alerts

Alerts appear under the signal path. Some are buttons that open the tab that fixes the problem:

- An address is asking to send video to your channel (opens **Connections**).
- OBS input rejected, or the reason OBS was disconnected, for example above the 20 Mbps limit.
- Fallback clip does not match the stream.
- No fallback yet, set one up in the **Fallback** tab.
- Connect Twitch to start streaming (opens **Connections**).
- A hold on the fallback: **Minimum Fallback Time** or **Finish Fallback Video** is keeping the stream on the fallback for the time shown.

### Bitrate Chart

The **Bitrate** card shows input (from OBS) and output (to Twitch) in Mbps, plus the **Frame Rate** measured from the stream's own timestamps.

- **Zoom:** the **-** and **+** buttons step through 10 s, 15 s, 30 s, 1, 2, 3, 5, 10, 15, 30 min, then 1, 2, 4 and 6 h. The default is one minute. Zooming out stops at the length of the running stream, and the relay keeps six hours of history.
- **Crop:** drag across the chart to crop it to that stretch. The picture then stands still and shows clock times. Press **Reset** to go back to the live view.
- The scale steps in 0.5 Mbps.

### Preview

The **Preview** button, left of **Start Stream**, appears whenever there is something to show: OBS is sending, a stream is running, or a fallback is loaded. It opens a window with the relay's video converted to 480p:

- before the stream starts, what OBS sends;
- while it runs, what goes out to Twitch, including the fallback;
- with no OBS, the fallback itself.

Nothing is sent to Twitch for a preview. The window says **Loading Preview** until it can play smoothly. The stream's sound plays, and **Sound On** or **Sound Off** switches it (a browser that refuses sound starts it off). The window shows the time left and closes by itself after a minute. Up to three previews run at once on the relay, and the relay needs FFmpeg for it. The **Fallback** tab has a **Preview Fallback** button that opens the same window on the fallback.

## Fallback Tab

The tab holds the fallback choices and three limits:

- **Black Screen**, **Image** and **Video** (with **Upload Video** and **Record Video**), plus **Preview Fallback**, **Download Video** and the **Delete** buttons.
- **Trigger On Frame Drops** (10% to 100%).
- **Max Fallback Time** (5 to 30 minutes).
- **Minimum Fallback Time** (**Default**, or 5 to 60 minutes).

All of it is explained in [Fallbacks](fallbacks.md).

## Connections Tab

- **Twitch** card with your account, a **Connected** or **Not Connected** badge, and **Connect Twitch** or **Disconnect**. **Disconnect** asks for confirmation. Without a connection the relay cannot start your stream. See [Twitch Setup](twitch-setup.md).
- **Getting Started** card with the steps to set up OBS, your address (or server and stream key), the list of connection requests and approved addresses, and the dock link. See [OBS Setup](obs-setup.md).

### The Dock Link

The dock link is shown at the end of **Getting Started**. There is one per streamer. It signs the dock in with limited rights, so the dock needs no Twitch login. **Reset** makes a new link, the old one stops working, and you paste the new one into OBS. Disconnecting Twitch does not change your dock link or your relay key.

## Advanced Tab

**Tools** are things that are rarely needed. Each is an **On**/**Off** switch.

| Tool | What it does |
|---|---|
| **Force Fallback** | Sends the fallback video now, even while OBS works. Available only while a stream runs. Useful to test the fallback or to hide something for a moment. |
| **Test Broadcast** | On by default. **Start Stream** then sends a private Twitch test that nobody can watch and that does not notify followers. Turning it off, which asks for confirmation, is the way to go live. It cannot change while a stream runs, and it is locked on a relay that only allows tests. See [Twitch Setup](twitch-setup.md). |
| **Start With OBS** | On by default. Starting to stream in OBS starts the broadcast too. Off: press **Start Stream** yourself. |
| **Finish Fallback Video** | Off by default. See [Fallbacks](fallbacks.md). |

**Buffer** is a slider from 0 to 10 seconds in steps of 0.1. It cannot change while a stream runs. See [Fallbacks](fallbacks.md#the-buffer).

Below that, read-only information:

- **Tracks:** the video and audio tracks the relay sees, with codec details.
- **Stream:** **Frames Missing** (share of expected frames that did not arrive over the last few seconds), **Buffered** and **Output Queue**.
- **Counters:** **Dropped** (should stay at 0), **Queue Full**, **Flushed**, **Silence Filled**, **Malformed** and **Fallbacks**. Hover each name for its meaning.
- **Recent Events:** the latest 20 events of the channel.

## Admin Tab

Admins see this tab. It shows a number in brackets when people are waiting for access.

| Card | Content |
|---|---|
| **Access Requests** | Only on a relay with the approval list. See [The Approval List](#the-approval-list). |
| **Relay** | Version, CPU (percent of one core), memory and uptime of the relay process. |
| **Usage** | A period switch (**24h**, **7d**, **30d**, **All**), then **Streaming Now**, **Stream Hours**, **Sessions**, **Data Out**, **Data In** and **On Fallback**, with one bar per day (UTC). A session counts in the period in which it ended. |
| **Current Sessions** | Every stream running now, each with a **Stop Stream** button for a streamer who cannot reach the dashboard. |
| **By Streamer** | Hours, sessions, longest session, data out, bitrate, time on the fallback and last stream for every channel. |
| **Users** | Role, Twitch connection, channels, sessions and dock links, with **Sign Out** (ends their browser sign-ins) and **Disconnect** (removes their Twitch connection). |
| **Recent Sessions** | The 25 most recent finished sessions and why each ended. |
| **Logs** | The relay's recent log, filtered by level (**Info**, **Warnings**, **Errors**, **Everything**), channel and search text. Anything that looks like a credential is hidden. The relay keeps the latest 2,000 entries in memory. |

The API refuses all of this to everyone else.

## Roles

| Role | Who | What they see |
|---|---|---|
| Streamer | Owner of a channel, or a person approved on the approval list | Their own channel only, on the tabs Dashboard, Fallback, Connections and Advanced. |
| Admin | Twitch accounts listed in `twitch.admin_user_ids`, and the operator token | Everything, including the Admin tab and every channel. |
| Dock link | Anyone holding a streamer's dock link | The dock for that channel: status, **Start Stream**, **Stop Stream**, **Add Time**, address approval. It cannot change settings, show keys or reach other channels. |

Admins can pick **User View** in the account menu to see the page the way a streamer does (no Admin tab, no channel list) and **Admin View** to go back. Only the display changes: the relay still treats you as an admin. The choice lasts for the browser session.

See [Twitch Setup](twitch-setup.md) for configuring admins.

## The Approval List

With `access.enabled` set, the relay does not accept everyone who signs in. Admins and the owners of configured channels are always in. Everyone else goes through these steps:

1. They sign in with Twitch. This only proves who they are.
2. They see **Access Needed**. They read the **Terms of Service & Privacy**, tick **I have read and accept the terms** and press **Request Access**. The page then says **Request Sent** and checks by itself until they are approved.
3. An admin answers in the **Admin** tab under **Access Requests**. The table lists the person, the status (**Waiting**, **Approved**, **Declined**, **Removed**), when they asked, and the terms version they accepted.
   - **Approve** makes their own channel and relay key and they can carry on at once.
   - **Decline** refuses the request. The person can ask again after 24 hours (**Request Access Again**).
   - **Remove Access** stops their stream, signs them out and switches their channel off. They can ask again after 24 hours. Approving them again brings the channel back.
4. When the terms change, everyone sees **The Terms Changed** and presses **Accept And Continue** before carrying on.

## The Dock

The dock is a small page for OBS's custom browser dock. It stays quiet on purpose and draws only while it is visible. Setting it up is described in [OBS Setup](obs-setup.md#the-obs-dock). It shows:

- the state (**Waiting...**, **Connecting**, **Live**, **Streaming**, **Fallback**, **No Video**, **Offline**), how long it has lasted, and a mode label that appears only for a **Test Broadcast** or a **Local** test (a normal live broadcast shows none);
- a chart of the last minute of bitrate and the **In**, **Out** and fps numbers;
- three status rows: **OBS**, **Relay** and the destination;
- **Ends in** with **Add Time** while the broadcast is on the fallback;
- one line for the most important problem;
- **Start Stream** or **Stop Stream** with confirmation, and a **Dashboard** link;
- **New OBS connection** with **Approve** and **Deny**, when an address is waiting.

The dock keeps its link on the device where you opened it. If the link is reset, the dock says the link was revoked or is not valid.

## Related

- [OBS Setup](obs-setup.md)
- [Fallbacks](fallbacks.md)
- [Twitch Setup](twitch-setup.md)
- [Architecture](architecture.md)
- [Deployment](deployment.md)
