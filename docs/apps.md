# Apps

The web player needs nothing: open the server's address in a browser.

The Pixel Radio apps for iPhone (with CarPlay), Android (with Android Auto), Mac (a menu bar player) and Windows (a tray
player) connect to any Pixel Radio server. The iPhone app is on the
[App Store](https://apps.apple.com/us/app/pixel-radio/id6834830521); the others are on their way to their stores.
[pixel-radio.app](https://pixel-radio.app) links to each one as it becomes available.

Each app asks for the server's address and your account's name and password. Each device signs in on its own; the
Account page lists them, and signing one out there signs it out of the app.

- **Outside your home network** the phones need HTTPS: put the server behind a [reverse proxy](reverse-proxy.md).
  The Mac and Windows apps work with plain HTTP on your own network.
- **Offline** (a car park, a tunnel): the phones keep the next picks and their files, so a station keeps playing, and
  they send what you played and voted when they're back online.
