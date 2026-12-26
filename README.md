# Togavsu Mileage Log

Staff log the trips they drive for a matter: the date, the matter, where they started, where they went, the miles, and why. Each trip can then become an expense on that matter at the firm's mileage rate. The page shows the amount before anything is saved.

The module makes no internet connections. It has no outside account and no AI.

## Installing the module

An admin installs **Mileage Log** from **Administrative > Modules and marketplace**. A firm without marketplace access downloads `mileage-log.signed.json` from this repository's release page and uploads it under **Install from a file**. All six permissions are required:

| Permission | Why |
| --- | --- |
| `matters:read` | List the matters you can see so you can pick one for a trip |
| `settings:read` | List the firm's expense types so you can pick one for a mileage expense |
| `expenses:write` | Save a trip as an expense on its matter, as you, through the core's expense rules |
| `expenses:read` | Check whether a trip's expense was already saved, so it isn't added twice |
| `layouts:read` | Show each person's arrangement of the Mileage Log screens |
| `layouts:write` | Save each person's changes to how the Mileage Log screens are arranged |

## Set the firm's rate

The module has no built-in rate. Until an admin sets one, the page says "No mileage rate is set," and nobody can make a mileage expense. Trips can still be logged.

The module's card has two settings:

- **Mileage rate**: dollars per mile, up to three decimal places, such as `0.70` or `0.655`. Blank means no rate.
- **Expense type**: the name of the expense type to choose first, such as `Mileage`. Blank means people pick each time. The type has to exist under the firm's expense types.

A change to the rate counts for trips that aren't expenses yet. A trip that is already an expense keeps the rate it was saved at.

## Log a trip

Open **Mileage Log** in the sidebar under Money. Fill in the form and press **Log trip**. The form shows what the trip comes to at the firm's rate while you type. Your trips show below the form, newest first. A trip that isn't an expense yet can be deleted, unless its expense is waiting to be confirmed.

## Make it an expense

Press **Make expense** on a trip. The next page shows the matter, the date, the miles, the rate, the amount, and the description. Pick the expense type and whether it's billable, then press **Save expense**. The expense is added to the matter as you, the same way as one typed on the matter's expenses page.

- The amount is the miles times the rate, rounded to the cent.
- If the firm has expense markup turned on, Togavsu adds it when the expense is saved, the same as any other expense. The module doesn't set a markup of its own.
- If the rate changed after you opened the page, nothing is saved, and the page asks you to look at the amount again.
- A trip becomes one expense, once. To change the expense, change it on the matter.
- If Togavsu doesn't confirm the save, the page says so and the trip shows **Not confirmed**. Press **Save expense** again. Mileage Log first checks whether Togavsu already has the expense, so it isn't added twice. It uses the amount, description, expense type, and Billable it sent the first time, even if the rate changed since. Until the save is confirmed, the trip can't be deleted.
- A firm that updates from an earlier version approves one new permission, `expenses:read`, which that check uses.

## Who can use it

The core decides who can add an expense to a matter. Today that's admins, attorneys, and staff. Accountant and client sign-ins can't use this page. Everyone who can use it can pick any matter, and nobody sees another person's trips.

## For agents

Every action is also a JSON endpoint under `/m/mileage-log/api/`, described at `/m/mileage-log/api/openapi.json`. Calls need a context token from the core.

| Operation | Method and path | What it does |
| --- | --- | --- |
| `listTrips` | `GET /api/trips` | Your trips, newest first, with the firm's rate |
| `logTrip` | `POST /api/trips` | Log a trip |
| `deleteTrip` | `DELETE /api/trips/{id}` | Delete a trip that is not yet an expense |
| `quoteTripExpense` | `GET /api/trips/{id}/quote` | Show what the expense would be; nothing is saved |
| `saveTripExpense` | `POST /api/trips/{id}/expense` | Save the trip as an expense on its matter |
| `getScreenLayout` | `GET /api/layouts/{page}` | How you have arranged a screen (`trips` or `expense`), with your saved setups |
| `changeScreenPanel` | `POST /api/layouts/{page}/panels/{panel}/{op}` | Move, hide, or show one panel (`op` is hide, show, up, down, side, or main) |
| `saveScreenSetup` | `POST /api/layouts/{page}/setups` | Save the current arrangement as a named setup |
| `openScreenSetup` | `POST /api/layouts/{page}/setups/{setup_id}/apply` | Open a saved setup |
| `defaultScreenSetup` | `POST /api/layouts/{page}/setups/{setup_id}/default` | Make a saved setup your default |
| `renameScreenSetup` | `POST /api/layouts/{page}/setups/{setup_id}/rename` | Rename a saved setup |
| `overwriteScreenSetup` | `POST /api/layouts/{page}/setups/{setup_id}/overwrite` | Replace a saved setup with the current arrangement |
| `deleteScreenSetup` | `DELETE /api/layouts/{page}/setups/{setup_id}` | Delete a saved setup |
| `resetScreenLayout` | `POST /api/layouts/{page}/reset` | Put a screen back to a saved setup or the standard layout |
| `setScreenRoleLayout` | `POST /api/layouts/{page}/role-layout` | Save the current arrangement as a role's starting layout (admins only) |

Togavsu turns each operation into a tool a firm's agents can call. Send the context token in the `X-Togavsu-Context-Token` header. A layout write takes an optional `Idempotency-Key` header, so a retry isn't made twice.

## Building and testing

```
go test ./...
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -installable -strict package
docker build -t togavsu-mileage-log .
```

The image is built on Ubuntu 26.04 with Go 1.27.5 and ships as a `scratch` image: the module binary, the CA certificates, the time zone data, and an empty `/tmp`. It runs as user `65532`.

The tests under `acceptance/` run the module against a real core. They need `TOGAVSU_TEST_DATABASE_URL` set to a Postgres superuser URL. Without it, they skip.

Mileage Log is free for a firm's own practice. Hosting it for other firms takes a paid license; see [LICENSE](LICENSE).
