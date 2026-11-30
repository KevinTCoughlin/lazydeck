@tool
class_name LazyDeckServerLauncher
extends RefCounted

## Starts `lazydeck serve` when no connection file exists. The child process
## intentionally outlives the editor: it may also be serving another engine
## integration, and preserving it matches the established terminal workflow.

const AUTOSTART_SETTING := "lazydeck/server/autostart"
const EXECUTABLE_SETTING := "lazydeck/server/executable"


static func auto_start_enabled() -> bool:
	var environment := OS.get_environment("LAZYDECK_AUTOSTART").to_lower()
	if environment == "0" or environment == "false":
		return false
	return bool(ProjectSettings.get_setting(AUTOSTART_SETTING, true))


static func executable() -> String:
	var environment := OS.get_environment("LAZYDECK_BIN")
	if environment != "":
		return environment
	return str(ProjectSettings.get_setting(EXECUTABLE_SETTING, "lazydeck"))


## The file [param binary] would run: [param binary] itself when it is a path,
## otherwise the first match on PATH. Empty when nothing matches. A relative
## path is returned unchecked, because it resolves against the editor's
## working directory, which this cannot see reliably.
static func resolve_executable(binary: String) -> String:
	if binary.contains("/") or binary.contains("\\"):
		if binary.is_absolute_path() and not FileAccess.file_exists(binary):
			return ""
		return binary
	var windows := OS.get_name() == "Windows"
	var names := PackedStringArray([binary])
	if windows and binary.get_extension() == "":
		names.append(binary + ".exe")
	for directory in OS.get_environment("PATH").split(";" if windows else ":", false):
		for name in names:
			var candidate := directory.path_join(name)
			if FileAccess.file_exists(candidate):
				return candidate
	return ""


## Returns {"started": bool, "error": String}. Existing but invalid connection
## files deliberately do not trigger a spawn, because overwriting a live
## service's diagnostic state would make the real problem harder to diagnose.
static func start_if_needed() -> Dictionary:
	if FileAccess.file_exists(LazyDeckConnectionLocator.default_path()):
		return {"started": false}
	if not auto_start_enabled():
		return {"started": false, "error": "lazydeck serve is not running; auto-start is disabled"}

	var binary := executable()
	if binary.strip_edges() == "":
		return {
			"started": false, "error": "lazydeck serve auto-start failed: no executable configured"
		}
	# Checked before spawning: on Linux and macOS create_process() forks
	# first, so a missing executable still returns a positive PID (the child
	# fails to exec and exits). Only a failed fork returns -1.
	var resolved := resolve_executable(binary)
	if resolved == "":
		return {
			"started": false,
			"error":
			(
				"lazydeck serve auto-start failed: %s was not found (set LAZYDECK_BIN or %s)"
				% [binary, EXECUTABLE_SETTING]
			),
		}
	var pid := OS.create_process(resolved, PackedStringArray(["serve"]))
	if pid <= 0:
		return {
			"started": false,
			"error":
			(
				"lazydeck serve auto-start failed: could not start %s (create_process returned %d)"
				% [resolved, pid]
			),
		}
	return {"started": true, "pid": pid}


## After [method start_if_needed] started [param pid], waits up to
## [param timeout_seconds] for its connection file. Returns what
## [method LazyDeckConnectionLocator.load_connection] returns, or an error as
## soon as the process has exited without writing one: a crash on startup
## (a bad devices.toml, say) or an executable that could not run.
static func wait_for_connection(
	tree: SceneTree, pid: int, timeout_seconds: float = 5.0
) -> Dictionary:
	var located := LazyDeckConnectionLocator.load_connection()
	var deadline := Time.get_ticks_msec() + int(timeout_seconds * 1000.0)
	while not located.get("ok", false) and Time.get_ticks_msec() < deadline:
		await tree.create_timer(0.25).timeout
		located = LazyDeckConnectionLocator.load_connection()
		if not located.get("ok", false) and not OS.is_process_running(pid):
			return {
				"ok": false,
				"error":
				(
					"lazydeck serve (pid %d) exited before it was ready; run `%s serve` in a terminal to see why"
					% [pid, executable()]
				),
			}
	return located
