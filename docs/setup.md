# Putting it live

Do these in order. `.env.example` explains each setting.

## 1. Host it

Any host that runs a Dockerfile works. Run one copy only, because sign in codes are kept in memory. Set `APP_URL`, `APP_SECRET`, `DATABASE_URL` and `OMI_WEBHOOK_KEY`.

The app makes its own tables in a private area of the database called `tesla_connect`. It does not touch other tables. When it is up, `APP_URL/health` answers with `"ok":true` and the demo car works.

## 2. Tesla

1. At [developer.tesla.com](https://developer.tesla.com), open your app. Allowed origin is `APP_URL`. Allowed redirect is `APP_URL/callback`. It needs vehicle information, vehicle commands and charging management.
2. Set `TESLA_CLIENT_ID` and `TESLA_CLIENT_SECRET`.
3. Restart. The server makes the key that opens your car, keeps it encrypted in the database, and registers itself with Tesla. The log says `registered with Tesla` when that worked, usually within a minute.

Already have a key from an earlier server at the same address? Set it as `TESLA_PRIVATE_KEY` first, and cars that approved it stay approved. Do not change `APP_SECRET` later. The saved key could not be read any more, and every car would have to approve a new one.

## 3. Omi

Open `APP_URL/setup`, paste your `OMI_WEBHOOK_KEY`, and scan the code with your phone. The page has a copy button for every field below, and takes the app id and API key at the end.

In the Omi app, make an app with these addresses. `KEY` is your `OMI_WEBHOOK_KEY`.

| Omi asks for | Value |
|---|---|
| Trigger | Real time transcript |
| Webhook URL | `APP_URL/omi/webhook?key=KEY` |
| App Home URL | `APP_URL/` |
| Chat tools manifest URL | `APP_URL/.well-known/omi-tools.json?key=KEY` |
| Setup Completed URL | leave empty |

Setup Completed has to stay empty. If it is filled in, Omi will not turn the app on until the car is connected, and the sign in code cannot reach you until the app is on.

Paste the App ID and API key from Omi into the setup page. They are checked with Omi, saved encrypted, and work at once. You can also set `OMI_APP_ID` and `OMI_APP_SECRET` on the host instead, and those win.

## 4. Your car

The first person to connect a Tesla is the owner of the server and gets the screen with the car and its buttons. Everyone after that only sees the steps to connect, then talks to Omi.

Turn the app on in Omi, open it, type the code, and sign in to Tesla. Then tap Approve so the car accepts the key. Stand next to the car for the first tries: flash the lights, then lock, then unlock.

## Leave Omi on its normal transcription

Omi can also transcribe on the phone (Settings, Developer Settings, Transcription). Do not use that with this app. It works on 5 seconds of audio at a time, still sends the text through Omi's servers, and does not match your voice, so the app could not tell you from other people.
