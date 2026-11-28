# Twitch Setup

This page covers how the relay talks to Twitch: signing in, connecting your stream key, registering the Twitch application, the configuration keys, test broadcasts versus going live, and relay keys.

Sections 1 and 2 are for streamers. The rest is for the person who runs the relay.

## 1. Signing In and Connecting Twitch

Signing in and connecting Twitch are two separate steps.

| Step | Where | What it does |
|---|---|---|
| Sign in | **Connect Twitch** on the sign-in page | Proves who you are. It asks Twitch for nothing but your identity (the `openid` scope), keeps no Twitch token and opens a session on the relay. |
| Connect Twitch | **Connect Twitch** on the **Connections** tab | Lets the relay read your stream key when you start streaming. It asks for the `openid` and `channel:read:stream_key` scopes and must come back as the same Twitch account you signed in with. |

- Signing out never disconnects Twitch, and disconnecting never signs you out.
- A stream that is already running is not affected by either, because it already has its key.
- Logging in and fetching a key never start a broadcast. Only **Start Stream** does (or **Start With OBS**, if you turned that on in **Advanced**).
- Until Twitch is connected, the dashboard says **Connect Twitch to start streaming**.
- If Twitch stops accepting your saved login, the relay forgets the connection and asks you to connect again. You stay signed in.

A browser stays signed in for 72 hours by default (`twitch.session_hours`), with at most 10 sessions per user.

## 2. What Is Stored

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/diagrams/where-keys-live-dark.png">
  <img alt="Diagram: OBS holds only a relay key, the relay holds an encrypted Twitch login, and the Twitch stream key is fetched at start and never stored" src="assets/diagrams/where-keys-live-light.png">
</picture>

| Stored | Not stored |
|---|---|
| Your Twitch user id, login name, display name and a link to your picture | Your Twitch stream key |
| After you connect: an encrypted Twitch refresh token | Access tokens (kept in memory only) |

The refresh token is encrypted with AES-256-GCM, using a key derived from the secret in `twitch.encryption_key_file`. It is tied to your user id, so a file copied under another user's name cannot be decrypted. The stream key is fetched from Twitch when a session needs it, kept in memory and never written or logged.

You can remove the connection at any time with **Disconnect** on the **Connections** tab, or on Twitch under **Settings**, then **Connections**. Disconnecting deletes the saved token and revokes the permission at Twitch. Your relay key and dock link stay, but the broadcast cannot start until you connect again.

## 3. Registering the Twitch Application

The relay operator does this once. It is a change on Twitch's side.

1. Open the Twitch developer console at `dev.twitch.tv/console` and register an application. The Twitch account needs two-factor authentication turned on.
2. Set **OAuth Redirect URLs** to exactly the relay's callback, for example:

   ```text
   https://relay.example.net/auth/twitch/callback
   ```

   The URL in the relay configuration (`twitch.redirect_url`) must be identical to the registered one, including the port. You can register several URLs. Twitch requires https for a public address, so the relay's web address needs a certificate (see [Deployment](deployment.md)).
3. Set **Client Type** to **Confidential**.
4. Copy the **Client ID** into `twitch.client_id`.
5. Create a **New Secret** and save it to a file outside the repository. Put the path in `twitch.client_secret_file`.
6. Create a secret for encrypting saved logins and put its path in `twitch.encryption_key_file`. Keep this file outside the data directory so a copy of the data cannot be read. It must be one non-empty line, for example a random 256-bit value (`lsr-dev keygen -out <file>` makes one for local work, and [Deployment](deployment.md) shows the commands for a server).
7. Optional: list admin accounts in `twitch.admin_user_ids`.
8. Set each channel's `twitch_user_id` and `output.stream_key_source`.

**Local development.** The relay accepts an `http` redirect URL only for `localhost`, and Twitch's console accepted `http://localhost:18090/auth/twitch/callback` when tried, so local work needs no certificate. Open the page as `http://localhost:18090/` rather than `127.0.0.1`, because the login cookie is per host name. Any other address needs https (`control.tls_cert_file` and `control.tls_key_file`). `lsr-dev mkcert` makes a throwaway certificate for local https. See [Local Development](local-development.md).

## 4. Configuration Keys

All keys live in the relay's JSON configuration file. Relative paths are resolved against the file's directory. Secrets are never stored in the file, only the paths to them.

### The `twitch` section

The section needs `data_dir` to be set, because saved logins are stored there.

| Key | Required | Meaning |
|---|---|---|
| `twitch.client_id` | Yes | Client ID from the Twitch developer console. |
| `twitch.client_secret_file` | Yes | File holding the application's client secret. |
| `twitch.redirect_url` | Yes | The registered callback. `http` is accepted only for `localhost`. |
| `twitch.encryption_key_file` | Yes | File holding the secret that encrypts saved Twitch logins. |
| `twitch.admin_user_ids` | No | Numeric Twitch user ids that get the Admin tab. They can always sign in. |
| `twitch.session_hours` | No | How long a browser stays signed in. Default 72, at most 2160. |

### Channel keys

| Key | Meaning |
|---|---|
| `channels[].twitch_user_id` | The numeric Twitch account that owns the channel. That account can sign in and control the channel, and is the only account whose stream key it uses. |
| `channels[].output.stream_key_source` | `file` (the default) reads the stream key from `output.stream_key_file`. `twitch` fetches it from the owner's connected Twitch account when a session starts. `twitch` needs the `twitch` section and a `twitch_user_id`. |
| `channels[].output.mode` | `local`, `private-test` or `public`. See [Test Broadcast And Going Live](#5-test-broadcast-and-going-live). |
| `channels[].output.enhanced_broadcasting` | `true` makes the channel use Twitch Enhanced Broadcasting. The **Getting Started** steps follow this setting. See [OBS Setup](obs-setup.md). |

A minimal example (placeholders only):

```json
{
  "data_dir": "data",
  "twitch": {
    "client_id": "REPLACE_WITH_THE_CLIENT_ID",
    "client_secret_file": "secrets/twitch-client-secret",
    "redirect_url": "https://relay.example.net/auth/twitch/callback",
    "encryption_key_file": "../outside-data/account-encryption.key",
    "session_hours": 72,
    "admin_user_ids": ["REPLACE_WITH_A_NUMERIC_TWITCH_USER_ID"]
  },
  "channels": [
    {
      "id": "main",
      "twitch_user_id": "REPLACE_WITH_THE_NUMERIC_TWITCH_USER_ID",
      "output": {
        "server_url": "rtmps://live.twitch.tv/app",
        "stream_key_source": "twitch",
        "mode": "private-test",
        "enhanced_broadcasting": true
      }
    }
  ]
}
```

`examples/relay.twitch.example.json` and `deploy/relay.example.json` hold complete files.

### Who May Sign In

Only the Twitch accounts named as a channel's `twitch_user_id` and the accounts in `twitch.admin_user_ids` can sign in. Anyone else is refused. The approval list changes that, as described below.

## Roles

The accounts in `twitch.admin_user_ids` are admins. They get the **Admin** tab, see every channel and can stop any stream. Everyone else sees only their own channel. See [Dashboard And Dock](dashboard.md#roles).

## The Approval List

The optional `access` section lets other people ask for access instead of editing the configuration:

```json
"access": {
  "enabled": true,
  "channel": {
    "output": {
      "server_url": "rtmps://live.twitch.tv/app",
      "stream_key_source": "twitch",
      "mode": "private-test"
    }
  }
}
```

| Key | Meaning |
|---|---|
| `access.enabled` | `true` lets anyone sign in with Twitch, but only admins, configured channel owners and approved people can use the relay. |
| `access.channel` | The template for the channel made for each approved person: its `output`, `delay_ms` and fallback timing. It must not set `id`, `twitch_user_id`, `ingest_key_sha256` or `fallback_clip`, because those belong to each person. `output.stream_key_source` must be `twitch`. |

The section needs the `twitch` section and `data_dir`. The list is stored in `access.json` in the data directory. How people ask and how an admin answers is described in [Dashboard And Dock](dashboard.md#the-approval-list). The terms people accept are in the web assets (`tos.js`) with a version, and a change of version makes everyone accept them again.

## 5. Test Broadcast and Going Live

A channel's `output.mode` is the most the relay allows for it:

| Mode | What it does |
|---|---|
| `local` | Sends only to a local test receiver. Nothing goes to Twitch. |
| `private-test` | Sends to Twitch with the bandwidth-test flag forced on. It is a private Twitch test. |
| `public` | Can go live for real. |

**Test Broadcast** on the **Advanced** tab decides which one is used on a `public` channel. It is on by default.

- **On:** **Start Stream** sends a private Twitch test. Nobody can watch it and followers are not notified. It is the way to check bandwidth and the setup.
- **Off:** **Start Stream** goes live. Turning it off asks you to confirm, and it cannot be changed while a stream is running.
- On a relay that only allows tests (`private-test`), or on a local test channel, the switch cannot be turned off.

Going live also needs the relay operator to unlock it on the server: `publishing.public_unlock` in the configuration, the environment variable `LSR_PUBLIC_PUBLISH_UNLOCK` for the relay process, and the channel's `mode` set to `public`. The steps are in [Deployment](deployment.md#9-going-live). `publishing.allow_private_test` allows private tests. Neither mode is possible inside tests or CI.

The mode chip in the dashboard header shows what is in force: **Local Test**, **Test Broadcast** or **Live**.

## 6. Relay Keys

The relay key is what OBS connects with. It is typed where OBS asks for the stream key, or sits at the end of the address in the Enhanced Broadcasting setup. It is independent of your Twitch stream key, which never leaves the relay.

- The relay makes one key per channel the first time the **Connections** tab is opened. It starts with `lsk_`.
- The **Connections** tab shows it, blurred until clicked, next to the OBS step that needs it.
- **Reset** (next to the address or the Stream Key) makes a new key. The old key stops working at once. Paste the new one into OBS.
- A channel can also have a fixed key set in the configuration as `ingest_key_sha256` (a SHA-256 digest only, made with `lsr-dev keygen`). Both kinds work.
- The relay keeps an encrypted copy of generated keys so the dashboard can show them again. The encryption key is derived from the operator token, so after rotating that token, use **Reset** to make new keys.
- A key alone is not enough to connect: new addresses must be approved. See [OBS Setup](obs-setup.md#approving-a-new-address).

## Limits

Two things are not verified on Twitch's side: that the bandwidth-test flag keeps an Enhanced Broadcasting session private, and how Twitch handles server-side transcoding, viewer playback, VOD tracks and long broadcasts through the relay.

## Related

- [OBS Setup](obs-setup.md)
- [Dashboard And Dock](dashboard.md)
- [Fallbacks](fallbacks.md)
- [Deployment](deployment.md)
- [Local Development](local-development.md)
- [Architecture](architecture.md)
