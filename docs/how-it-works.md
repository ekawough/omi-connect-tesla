# How it works, and why it is fast

## The path of a command

1. Omi sends us what it heard, about once a second.
2. We look for "Hey Tesla" and match the words after it to a fixed list. This takes well under a millisecond. No AI model is called.
3. We sign the command and send it to Tesla's Fleet API, which passes it to the car.
4. If the car is awake, that is all. The answer goes back to Omi as a notification.
5. If the car is asleep, Tesla says so right away. Only then do we wake it, check every 1.5 seconds, and send the command the moment it is up.

## Why the old one lagged

| Old | New |
|---|---|
| Woke the car and waited 2.5 seconds before every command | Sends first, wakes only a sleeping car |
| Asked an AI model when a phrase was not on its list | Fixed list, no model |
| Three programs in a chain: web server, sign in server, Tesla proxy | One program that uses Tesla's library directly |
| Woke every car every 10 minutes to keep it ready | Never wakes a car unless you ask for something |
| Tesla sign in ran out after about 8 hours and was not renewed | Renewed in the background before it runs out |

Waking on a timer also cost money. Tesla charges $1 for 50 wakes, so 144 a day is about $86 a month for one car. Commands are $1 for 1,000, and Tesla gives a $10 credit each month.

What we cannot speed up is a car in deep sleep. Tesla says waking takes 10 to 60 seconds. We tell you it is waking, and tell you again when the command is done.

## Words worth knowing

**Fleet API.** Tesla's official web service for apps.

**Vehicle Command Protocol.** Newer Teslas only obey commands signed with a key the owner has approved. Tesla passes the message along but cannot forge it. The server makes our key at its first start and keeps it encrypted in the database (or uses `TESLA_PRIVATE_KEY` if you set one). Its public half sits at `/.well-known/appspecific/com.tesla.3p.public-key.pem`, where Tesla looks for it.

**Two computers in the car.** One handles doors, the other the touchscreen. We open a secure session only with the one a command needs, so unlocking never waits for the touchscreen.

**Access and refresh tokens.** Signing in gives a token that lasts about 8 hours and a second one that buys the next. The second works once, so two renewals at the same time would sign you out. A lock on the database row prevents that.

**Webhook.** An address that another service calls when something happens. Omi calls `/omi/webhook` when it hears speech. If we answer with errors too often, Omi switches the app off, so car problems are reported as messages and not as errors.

## Choices about safety

* If the car's answer gets lost, locking is tried again because locking twice is harmless. Honking and trunks are not, because the second press would undo or repeat the first.
* Asking about the battery never wakes the car. For a sleeping car we show Tesla's last saved reading and say how old it is.
* At most 20 commands a minute. Tesla's own limit is 30.

## Where things are

| Folder | What it does |
|---|---|
| `internal/voice` | turns words into commands |
| `internal/tesla` | talks to Tesla, and holds the demo car |
| `internal/store` | saves accounts, encrypted |
| `internal/app` | Omi, the web pages, and the rules between them |

## Sources

* [Fleet API best practices](https://developer.tesla.com/docs/fleet-api/getting-started/best-practices)
* [Billing and limits](https://developer.tesla.com/docs/fleet-api/billing-and-limits)
* [Vehicle endpoints](https://developer.tesla.com/docs/fleet-api/endpoints/vehicle-endpoints)
* [Sign in tokens](https://developer.tesla.com/docs/fleet-api/authentication/third-party-tokens)
* [Tesla's vehicle command library](https://github.com/teslamotors/vehicle-command)
* [Omi's source code](https://github.com/BasedHardware/omi)
* [tesla-fleet-voice](https://github.com/JPInert/tesla-fleet-voice), the closest thing we found. It also sends first and wakes second.
