# Putting it live

Do these in order. `.env.example` explains each setting.

## 1. Host it

Any host that runs a Dockerfile works. Run one copy only, because sign in codes are kept in memory. Set `APP_URL`, `APP_SECRET`, `DATABASE_URL` and `OMI_WEBHOOK_KEY`.

The app makes its own tables in a private area of the database called `tesla_connect`. It does not touch other tables. When it is up, `APP_URL/health` answers with `"ok":true` and the demo car works.

## 2. Tesla

1. At [developer.tesla.com](https://developer.tesla.com), open your app. Allowed origin is `APP_URL`. Allowed redirect is `APP_URL/callback`. It needs vehicle information, vehicle commands and charging management.
2. Set `TESLA_CLIENT_ID` and `TESLA_CLIENT_SECRET`.
3. Set `TESLA_PRIVATE_KEY`. If you still have the key from the old server and keep the same address, use it, and cars that approved it stay approved. Otherwise make one with `go run . keygen`. Keep it secret. It opens cars.
4. Restart, then register once with the same settings: `go run . register`.

## 3. Omi

In the Omi app, make an app with these addresses. `KEY` is your `OMI_WEBHOOK_KEY`.

| Omi asks for | Value |
|---|---|
| Trigger | Real time transcript |
| Webhook URL | `APP_URL/omi/webhook?key=KEY` |
| App Home URL | `APP_URL/` |
| Chat tools manifest URL | `APP_URL/.well-known/omi-tools.json?key=KEY` |
| Setup Completed URL | leave empty |

Setup Completed has to stay empty. If it is filled in, Omi will not turn the app on until the car is connected, and the sign in code cannot reach you until the app is on.

Copy the app id and secret into `OMI_APP_ID` and `OMI_APP_SECRET`, and restart.

## 4. Your car

Turn the app on in Omi, open it, type the code, and sign in to Tesla. Then tap Approve so the car accepts the key. Stand next to the car for the first tries: flash the lights, then lock, then unlock.

## Leave Omi on its normal transcription

Omi can also transcribe on the phone (Settings, Developer Settings, Transcription). Do not use that with this app. It works on 5 seconds of audio at a time, still sends the text through Omi's servers, and does not match your voice, so "only my voice" would refuse to open the car.
