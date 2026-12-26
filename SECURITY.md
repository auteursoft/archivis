# Security policy

Archivis catalogues photo archives on your own computer. Its catalogue holds
private things: people's names and faces, and where and when photos were
taken. Reports of anything that puts those, the photos themselves or the
computer at risk are welcome.

## Supported versions

| Version | Security fixes |
|---|---|
| The newest release, and `main` | Yes |
| Older releases | No: [update](DEPLOY.md#updating) |

Fixes are made on `main` and go out with the next release. `archivis version`
shows which version you have.

## Reporting a vulnerability

**Please don't open a public issue, discussion or pull request for a
vulnerability.** Report it privately, in one of these ways:

1. **On GitHub (preferred):** [report a vulnerability](https://github.com/auteursoft/archivis/security/advisories/new).
   Only you and the maintainers can see it.
2. **By email:** archivis.net@gmail.com, with "security" in the subject.

Please include:

- what someone could do with it, and what they need first (network access, an
  account and its role, a file you index)
- the steps to reproduce it
- the output of `archivis version`, and your operating system
- how Archivis is reached: this computer only, a home network, or the
  internet through a proxy
- a suggested fix, if you have one

Test only on your own installation, and please don't send other people's
photos or a real catalogue. A small made-up example is enough.

## What to expect

- **Within 48 hours:** we confirm that we have the report.
- **Within 1 week:** we tell you whether we can reproduce it, and how serious
  we think it is.
- **A fix:** we aim for 2 weeks for critical and high severity, and 4 weeks
  for medium and low.
- **Publication:** we agree the date with you, at most 90 days after the
  report, and credit you unless you prefer otherwise.

## What counts

For example:

- seeing photos, names or other catalogue data without signing in, or beyond
  what an account's role allows
- getting around the password, sign-in limits, sessions or invitation links
- another website making changes through a signed-in person's browser
- a crafted photo, sidecar or folder name that runs code, reads or changes
  files it shouldn't, or stops the server
- Archivis losing, overwriting or moving original photos in a way nobody
  asked for, if someone could cause it on purpose
- `archivis setup` accepting a file that is not the one it expects

These are not vulnerabilities in Archivis:

- what [Known limits](#known-limits) describes
- anything that needs control of the computer, or of an admin account, already
- wrong names, scores or tags from the models: please open an
  [issue](https://github.com/auteursoft/archivis/issues)
- a flaw in a library or converter Archivis uses, unless Archivis makes it
  reachable: report it to that project, and tell us if we need to update

## How Archivis protects a catalogue

- **On this computer unless you choose otherwise.** The web interface listens
  on `127.0.0.1`. It warns when it is opened to a network with no password
  and no accounts.
- **Nothing is sent away.** Photos are analysed on your computer, there is no
  telemetry, and the pages load nothing from other sites. Archivis itself
  connects to the internet only when you run `archivis setup`, to download
  its models and the ONNX Runtime. Each download must match a SHA-256
  checksum in the source code. The one link that carries something from a
  photo is the map link on its page: following it gives OpenStreetMap the
  photo's location.
- **Accounts and roles.** Viewers browse, editors also label and download
  originals, and admins manage accounts and settings. Passwords are stored as
  Argon2id hashes, and sign-in and invitation tokens only as hashes. Repeated
  failed sign-ins have to wait. Changing a password or disabling an account
  signs it out everywhere. [Accounts](DEPLOY.md#accounts) has the details.
- **Web pages.** Changes requested by other websites are refused, and pages
  can't be embedded in other sites. Originals are looked up by their number
  in the catalogue, never by a path in the request.

## Known limits

- **No HTTPS of its own.** Over plain HTTP, passwords and photos cross the
  network unencrypted. Beyond a network you trust, use an SSH tunnel, or HTTPS
  through a proxy such as Caddy:
  [Using it from other devices](DEPLOY.md#using-it-from-other-devices).
- **No password until you set one.** Without accounts or a password, anyone
  who can reach the web interface can see the photos, change names and
  settings, and flag photos to be moved to slow storage or deleted.
- **The shared password has no sign-in limit.** The limit on failed sign-ins
  is for accounts only. Use accounts if Archivis can be reached from the
  internet.
- **The catalogue is not encrypted.** Names, face data, places and dates,
  previews and the accounts' password hashes are in the data folder
  (`~/.archivis` unless you chose another), and in backups of it. Use an
  encrypted disk, and keep backups as private as the photos.
- **Other accounts on the same computer may be able to read the data folder**,
  depending on your home folder's permissions. To be sure they can't:
  `chmod 700 ~/.archivis`.
- **HEIC and AVIF photos are opened by another program**: `sips` on macOS, or
  `heif-convert`, ImageMagick or libvips. Keep those up to date.
