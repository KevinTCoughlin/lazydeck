extends SceneTree

# Headless test of LazyDeckServerLauncher (auto-starting `lazydeck serve`),
# run by scripts/godot-integration-test.sh after the main integration test,
# with no server running and no connection file. Covers:
#   - auto-start disabled
#   - a missing executable, by absolute path and by bare name: refused
#     before spawning, because create_process() still returns a PID for one
#   - an executable that exits at once: reported as soon as it is gone,
#     not after the full wait
#   - a real start (LAZYDECK_TEST_FIXTURE_BIN, a wrapper that runs
#     `lazydeck serve --fixture`): the connection file appears and the API
#     answers
#   - a connection file that already exists: nothing is spawned
#
# Every case sets LAZYDECK_BIN / LAZYDECK_AUTOSTART itself, so the result
# doesn't depend on the caller's environment.

var _spawned_pid := 0


func _initialize() -> void:
	call_deferred("_run")


func _run() -> void:
	var failure: String = await _check_all()
	if _spawned_pid > 0 and OS.is_process_running(_spawned_pid):
		OS.kill(_spawned_pid)
	if failure != "":
		push_error(failure)
		quit(1)
		return
	print("autostart: all cases passed")
	quit(0)


func _check_all() -> String:
	if FileAccess.file_exists(LazyDeckConnectionLocator.default_path()):
		return "a connection file already exists; run this with no lazydeck serve"
	var failure := _check_refusals()
	if failure == "":
		failure = await _check_early_exit()
	if failure == "":
		failure = await _check_real_start()
	return failure


func _check_refusals() -> String:
	OS.set_environment("LAZYDECK_AUTOSTART", "0")
	OS.set_environment("LAZYDECK_BIN", "lazydeck")
	var disabled := LazyDeckServerLauncher.start_if_needed()
	if disabled.get("started", true) or not str(disabled.get("error", "")).contains("disabled"):
		return "auto-start disabled should refuse with a reason: %s" % [disabled]

	OS.set_environment("LAZYDECK_AUTOSTART", "1")
	for missing in ["/nonexistent/lazydeck", "no-such-lazydeck-binary"]:
		OS.set_environment("LAZYDECK_BIN", missing)
		var result := LazyDeckServerLauncher.start_if_needed()
		if result.get("started", true) or not str(result.get("error", "")).contains("not found"):
			return (
				"a missing executable (%s) should be refused before spawning: %s"
				% [missing, result]
			)
	print("autostart: disabled and missing executables are refused")
	return ""


func _check_early_exit() -> String:
	# `false serve` runs and exits 1 at once, like a serve that crashes on a
	# bad devices.toml.
	OS.set_environment("LAZYDECK_BIN", "false")
	var launch := LazyDeckServerLauncher.start_if_needed()
	if not launch.get("started", false):
		return "an executable on PATH should start: %s" % [launch]
	var started_at := Time.get_ticks_msec()
	var located: Dictionary = await LazyDeckServerLauncher.wait_for_connection(
		self, int(launch["pid"])
	)
	var waited := Time.get_ticks_msec() - started_at
	if located.get("ok", false) or not str(located.get("error", "")).contains("exited"):
		return "a process that exits at once should be reported as exited: %s" % [located]
	if waited > 2000:
		return "the early exit took %d ms to report; it should not wait out the timeout" % waited
	print("autostart: an early exit is reported after %d ms" % waited)
	return ""


func _check_real_start() -> String:
	var fixture := OS.get_environment("LAZYDECK_TEST_FIXTURE_BIN")
	if fixture == "":
		return "LAZYDECK_TEST_FIXTURE_BIN is not set"
	OS.set_environment("LAZYDECK_BIN", fixture)
	var launch := LazyDeckServerLauncher.start_if_needed()
	if not launch.get("started", false):
		return "the fixture server should start: %s" % [launch]
	_spawned_pid = int(launch["pid"])
	var located: Dictionary = await LazyDeckServerLauncher.wait_for_connection(self, _spawned_pid)
	if not located.get("ok", false):
		return "the started server never wrote a connection file: %s" % [located]
	var client := LazyDeckClient.new(located["info"])
	root.add_child(client)
	var health: Dictionary = await client.get_health()
	client.queue_free()
	if not health.get("ok", false):
		return "the started server did not answer: %s" % [health]
	print("autostart: started pid %d and it answered" % _spawned_pid)

	var again := LazyDeckServerLauncher.start_if_needed()
	if again.get("started", true) or again.has("error"):
		return "a running server's connection file should prevent a second spawn: %s" % [again]
	print("autostart: an existing connection file prevents a second spawn")
	return ""
