# Valve's on-device `steam-devkit-rpc`, as a test fixture

Unmodified copies of two files from Valve's SteamOS devkit client
(`client/devkit-utils/` in
[flibitijibibo/steamos-devkit](https://github.com/flibitijibibo/steamos-devkit),
MIT, see `python/vendor/LICENSE-steamos-devkit`):

- `devkit-utils/steam-devkit-rpc` at commit `64673c4` ("fix url encoding", 2022-08-08)
- `devkit-utils/devkit_utils/__init__.py` at commit `1b01e76` (2022-06-08)

On a devkit these live in `~/devkit-utils`, put there by Valve's own devkit
client. lazydeck never uploads them. `python/test_cli.py`'s `LaunchTests`
runs this script for real, with `HOME` pointed at a temporary directory and a
fake Steam client answering over the same pipe and response-file protocol, so
`cmd_launch` is tested against the script's actual stdout, stderr and exit
status rather than a guess at them. They are test data only and are not
packaged.
