# Tesla Connect for Omi

Wear your Omi, say "Hey Tesla, unlock my car", and it unlocks.

It is one small Go program and one Postgres database. It hears you through Omi, signs the command with Tesla's own library, and sends it straight to Tesla.

## Try it now, with no keys

```
go run .
```

Open http://localhost:3000 and press "Try it on a demo car". The demo car runs the same code as a real one, and it can fall asleep too.

## What you can say

Start with "Tesla" or "Hey Tesla". You can pause after it, and you can ask for two things at once.

| Say | What happens |
|---|---|
| lock, unlock | doors |
| open the trunk, pop the frunk | trunks |
| warm up the car, turn off the climate, set it to 72 | climate |
| defrost, turn on my seat heater | winter |
| start charging, stop charging, charge to 80 percent | charging |
| open the charge port | charge port |
| vent the windows, close the windows | windows |
| turn on sentry mode | Sentry |
| honk, flash the lights | find the car |
| start the car | drive without a key for two minutes |
| how much battery do I have | battery, range, locks |

You can also ask inside Omi's chat.

## Safety

* The car opens only when Omi is sure the owner spoke, until the owner reads the risk and chooses quick unlock. Quick unlock also opens when Omi cannot tell, so someone nearby could open the car. Starting the car always needs the owner's voice, and a voice Omi knows is someone else's is always refused. Treat all of this as a filter and not as a lock.
* The dashboard opens only with a code sent to your Omi app.
* Tesla tokens are encrypted before they are saved. What you say is never saved, only which command ran.
* Calls that claim to be from Omi are refused without the secret key.

## More

* [How it works, and why it is fast](docs/how-it-works.md)
* [Putting it live](docs/setup.md)

## Tests

```
go test -race ./...
```

Set `TEST_DATABASE_URL` to an empty Postgres database to include the database tests.

Questions or problems: support@omideveloper.com

MIT licensed. Built by [Omi Developer](https://omideveloper.com). Not made or endorsed by Tesla.
