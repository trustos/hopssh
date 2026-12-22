//! hopssh desktop client (Tauri 2 shell).
//!
//! Responsibilities of this layer:
//!   1. Spawn the bundled `hop-agent` binary as a child process.
//!   2. Parse the `HOPSSH_LOCAL_API:<host:port>:<token>` line from stdout
//!      so the WebView knows where to talk.
//!   3. Expose a `local_api_endpoint` Tauri command so the JS layer can
//!      ask for the agent endpoint after window load.
//!   4. Build a system tray with a connect/disconnect-aware icon.
//!   5. Cleanly shut down the child on app quit.
//!
//! What this layer DOES NOT do: any networking logic. The agent owns
//! all mesh state; this is a thin UI host.

use std::path::PathBuf;
use std::process::Child;
use std::sync::Arc;

use parking_lot::Mutex;
use serde::Serialize;
use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::TrayIconBuilder;
use tauri::{AppHandle, Emitter, Manager, State};
use tauri_plugin_updater::UpdaterExt;

mod agent;
#[cfg(target_os = "macos")]
mod one_copy;

/// Endpoint published to the JS layer once the agent prints
/// HOPSSH_LOCAL_API. Stored on the global app state so commands can read
/// it later.
#[derive(Clone, Serialize)]
pub struct LocalAgentEndpoint {
    pub host: String,  // "127.0.0.1:54321"
    pub token: String, // hex bearer token
}

#[derive(Default)]
pub struct AppState {
    pub endpoint: Mutex<Option<LocalAgentEndpoint>>,
    pub child: Mutex<Option<Child>>,
    /// The status lines the tray menu shows (set_tray_status_lines).
    pub tray_lines: Mutex<Vec<String>>,
    /// The update desktop_update_check found, kept for desktop_update_install.
    pub update: Mutex<Option<tauri_plugin_updater::Update>>,
}

impl AppState {
    /// Kill the child agent process, waiting briefly for clean exit.
    /// Idempotent — safe to call repeatedly.
    pub fn shutdown_agent(&self) {
        let mut guard = self.child.lock();
        if let Some(mut child) = guard.take() {
            log::info!("shutting down hop-agent child (pid {})", child.id());
            // Try a graceful kill; on Unix this is SIGKILL via Rust's
            // std::process::Child::kill. The agent doesn't currently
            // ship a SIGTERM-then-SIGKILL window from us, but the OS
            // sends signals in process group on shutdown and the agent
            // already handles that; this is the explicit fallback.
            let _ = child.kill();
            let _ = child.wait();
        }
    }
}

impl Drop for AppState {
    fn drop(&mut self) {
        self.shutdown_agent();
    }
}

#[tauri::command]
fn local_api_endpoint(state: State<'_, Arc<AppState>>) -> Result<LocalAgentEndpoint, String> {
    state
        .endpoint
        .lock()
        .clone()
        .ok_or_else(|| "agent endpoint not yet available; agent may still be starting".into())
}

/// Force-retry the system-agent probe. Wired to the WebView's "Retry"
/// button on the Disconnected screen so a user staring at "hopssh
/// isn't running" can manually kick the .app out of the stuck state
/// instead of having to quit + relaunch.
///
/// v0.10.87 (Phase W). Pre-fix the Retry button only re-ran
/// `agent.refresh()` against the same broken state.endpoint=None,
/// which was guaranteed to keep failing.
///
/// v0.10.89 (Phase X). The "is_some" early-return was itself a bug:
/// when state.endpoint pointed at a DEAD port (post-LaunchDaemon-
/// restart), the Retry button silently no-op'd and the user was
/// stuck again. Now we TCP-probe the cached endpoint via
/// `endpoint_alive`; if it fails the predicate, we clear and
/// re-attach — exactly what the user expects when they click Retry.
/// Also called by the JS SSE-failure-recovery path so the .app
/// self-heals on daemon restart without user action (see local-api.ts
/// subscribeEvents catch handler).
#[tauri::command]
fn retry_attach_system_agent(
    app: AppHandle,
    state: State<'_, Arc<AppState>>,
) -> Result<(), String> {
    let stale = match state.endpoint.lock().as_ref() {
        None => true,
        Some(ep) => !crate::agent::endpoint_alive(ep),
    };
    if !stale {
        // Truly attached — no-op is correct.
        return Ok(());
    }
    if !crate::agent::system_mirror_files_exist() {
        return Err(
            "no system-mode mirror files found — this device doesn't appear to be in system mode"
                .into(),
        );
    }
    // Clear stale endpoint BEFORE re-attach. This makes the agent-ready
    // event a real transition signal for the JS listener (which resets
    // the module-level endpoint cache) and keeps the log line below
    // honest.
    *state.endpoint.lock() = None;
    match crate::agent::try_attach_to_system_agent() {
        Some(ep) => {
            let host = ep.host.clone();
            *state.endpoint.lock() = Some(ep);
            let _ = app.emit("agent-ready", ());
            log::info!("retry_attach_system_agent: attached to {host}");
            Ok(())
        }
        None => Err("system-mode daemon is not reachable yet — try again in a few seconds".into()),
    }
}

#[tauri::command]
fn show_main_window(app: AppHandle) -> Result<(), String> {
    if app.get_webview_window("main").is_none() {
        return Err("main window not found".into());
    }
    show_main(&app);
    Ok(())
}

/// Shows and focuses the main window. Every path back to the window goes
/// through here (the tray, a Dock click, the command): on macOS the Dock
/// entry comes back first, because the OS honors the activation policy
/// when the app activates. Phase N's bug was a path that skipped this.
fn show_main(app: &AppHandle) {
    #[cfg(target_os = "macos")]
    let _ = app.set_activation_policy(tauri::ActivationPolicy::Regular);
    if let Some(w) = app.get_webview_window("main") {
        let _ = w.show();
        let _ = w.unminimize();
        // set_focus() in Tauri 2 calls NSApp.activate(ignoringOtherApps:true)
        // on macOS, which is required to bring the Dock icon to the
        // foreground after the policy flip above.
        let _ = w.set_focus();
    }
}

/// macOS: whether the app is a regular app (Dock icon and Cmd-Tab entry)
/// right now. It is while the main window or a terminal window is shown,
/// and always when the user keeps hopssh in the Dock. Otherwise the app is
/// a menu bar utility.
#[cfg(any(target_os = "macos", test))]
fn dock_regular(keep_in_dock: bool, main_visible: bool, other_window_visible: bool) -> bool {
    keep_in_dock || main_visible || other_window_visible
}

/// Puts the macOS activation policy in line with the window state. Called
/// wherever a window is shown or hidden. `ignore` is a window that is
/// going away and must not count as shown. No-op off macOS.
#[cfg(target_os = "macos")]
fn sync_dock_policy(app: &AppHandle, main_visible: bool, ignore: Option<&str>) {
    let other_window_visible = app.webview_windows().iter().any(|(label, w)| {
        label.as_str() != "main"
            && Some(label.as_str()) != ignore
            && w.is_visible().unwrap_or(false)
    });
    let keep = read_desktop_prefs().keep_in_dock;
    let policy = if dock_regular(keep, main_visible, other_window_visible) {
        tauri::ActivationPolicy::Regular
    } else {
        tauri::ActivationPolicy::Accessory
    };
    let _ = app.set_activation_policy(policy);
}

#[cfg(not(target_os = "macos"))]
fn sync_dock_policy(_app: &AppHandle, _main_visible: bool, _ignore: Option<&str>) {}

fn main_window_visible(app: &AppHandle) -> bool {
    app.get_webview_window("main")
        .and_then(|w| w.is_visible().ok())
        .unwrap_or(false)
}

/// Phase N: simple file-backed preference, persisted in desktop-prefs.json
/// (see desktop_prefs_path) so the choice survives across .app updates and
/// reinstalls (we take care to NOT wipe this file in install-mac.sh's
/// reinstall path).
///
/// Single-key JSON keeps the structure trivial; future per-user
/// preferences can land here without versioning gymnastics.
#[derive(serde::Deserialize, serde::Serialize, Default)]
struct DesktopPrefs {
    // macOS: keep hopssh in the Dock. Off by default: hopssh lives in the
    // menu bar, and its Dock icon and Cmd-Tab entry show while the window
    // is open. Files written before this field carry `hide_from_dock`; it is
    // ignored, since both of its values map to this default (see the
    // legacy_hide_from_dock test).
    #[serde(default)]
    keep_in_dock: bool,

    // Phase Y (v0.10.90): autostart the .app on macOS login. Defaults
    // to OFF on a fresh install — the user explicitly opts in, never
    // surprised by a LaunchAgent file appearing behind their back. The
    // first time the user converts to "Keep connected in the background" (system
    // mode) we auto-flip this to ON, since opting into an always-on
    // daemon implies wanting the tray on login too. After the user
    // touches the toggle in Settings (start_at_login_explicit=true)
    // their choice always wins, regardless of mode transitions.
    #[serde(default)]
    start_at_login: bool,

    // True once the user has actively flipped the start_at_login
    // toggle in Settings. Used by convert_to_system_service to decide
    // whether to auto-enable autostart (only auto-enables on first
    // convert IF the user hasn't expressed an explicit choice yet).
    #[serde(default)]
    start_at_login_explicit: bool,

    // Windows and Linux: closing the main window keeps hopssh in the tray.
    // On a Linux desktop with no tray host, closing quits instead. These two
    // flags make the next launch say why, once (take_no_tray_notice).
    #[serde(default)]
    no_tray_notice_pending: bool,
    #[serde(default)]
    no_tray_notice_said: bool,
}

/// Where desktop-prefs.json lives, per OS: ~/Library/Application Support/hopssh
/// on macOS, $XDG_CONFIG_HOME/hopssh (default ~/.config/hopssh) on Linux, and
/// %APPDATA%\hopssh on Windows. Takes the environment values as arguments, so
/// the choice is testable without touching the process environment.
fn desktop_prefs_path_in(
    os: &str,
    home: Option<&std::path::Path>,
    xdg_config_home: Option<&std::path::Path>,
    appdata: Option<&std::path::Path>,
) -> Option<PathBuf> {
    let dir = match os {
        "macos" => home?.join("Library/Application Support/hopssh"),
        "windows" => appdata?.join("hopssh"),
        // XDG: a relative $XDG_CONFIG_HOME is invalid and ignored.
        _ => match xdg_config_home.filter(|p| p.is_absolute()) {
            Some(xdg) => xdg.join("hopssh"),
            None => home?.join(".config/hopssh"),
        },
    };
    Some(dir.join("desktop-prefs.json"))
}

fn desktop_prefs_path() -> Option<PathBuf> {
    let home = std::env::var_os("HOME").map(PathBuf::from);
    let xdg = std::env::var_os("XDG_CONFIG_HOME").map(PathBuf::from);
    let appdata = std::env::var_os("APPDATA").map(PathBuf::from);
    desktop_prefs_path_in(
        std::env::consts::OS,
        home.as_deref(),
        xdg.as_deref(),
        appdata.as_deref(),
    )
}

/// Where older builds kept the prefs file: under the home folder, on every OS.
fn legacy_desktop_prefs_path() -> Option<PathBuf> {
    let home = std::env::var_os("HOME").map(PathBuf::from);
    desktop_prefs_path_in("macos", home.as_deref(), None, None)
}

/// Copies the prefs file from the old location to the per-OS one, once: only
/// when the new file is absent. The old file is left where it is.
fn migrate_legacy_prefs(new_path: &std::path::Path, legacy_path: &std::path::Path) {
    if new_path.exists() || !legacy_path.exists() {
        return;
    }
    if let Some(parent) = new_path.parent() {
        if let Err(e) = std::fs::create_dir_all(parent) {
            log::warn!("could not create {}: {e}", parent.display());
            return;
        }
    }
    if let Err(e) = std::fs::copy(legacy_path, new_path) {
        log::warn!("could not copy prefs from {}: {e}", legacy_path.display());
    }
}

fn read_desktop_prefs() -> DesktopPrefs {
    let Some(p) = desktop_prefs_path() else {
        return DesktopPrefs::default();
    };
    if let Some(legacy) = legacy_desktop_prefs_path() {
        migrate_legacy_prefs(&p, &legacy);
    }
    read_desktop_prefs_at(&p)
}

fn read_desktop_prefs_at(p: &std::path::Path) -> DesktopPrefs {
    let Ok(data) = std::fs::read(p) else {
        return DesktopPrefs::default();
    };
    // Phase EE F1: don't silently eat parse failures. A corrupt
    // desktop-prefs.json was previously masked by `unwrap_or_default()`,
    // making "Show in Dock" / "Open on login" preferences silently
    // disappear. Log a clear warning so the corruption is visible in
    // the agent log + Console.app.
    serde_json::from_slice(&data).unwrap_or_else(|err| {
        eprintln!(
            "[desktop-prefs] WARN: parse failed for {}: {} — falling back to defaults",
            p.display(),
            err
        );
        DesktopPrefs::default()
    })
}

fn write_desktop_prefs(prefs: &DesktopPrefs) -> Result<(), String> {
    let p = desktop_prefs_path().ok_or("no settings folder found for this user")?;
    write_desktop_prefs_at(&p, prefs)
}

fn write_desktop_prefs_at(p: &std::path::Path, prefs: &DesktopPrefs) -> Result<(), String> {
    if let Some(parent) = p.parent() {
        std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let data = serde_json::to_vec_pretty(prefs).map_err(|e| e.to_string())?;
    std::fs::write(p, data).map_err(|e| e.to_string())
}

#[tauri::command]
fn get_keep_in_dock() -> bool {
    read_desktop_prefs().keep_in_dock
}

/// What the session bus says about a tray host. `Unknown` means the question
/// could not be asked (no dbus-send, no session bus, a stuck bus). It is not a
/// no: a guess either way could drop the connection or strand the window.
// Only the Linux probe builds Present and Absent; elsewhere they are unused.
#[cfg_attr(not(any(target_os = "linux", test)), allow(dead_code))]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum TrayHost {
    Present,
    Absent,
    Unknown,
}

/// What closing the main window does.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum CloseAction {
    /// Hide the window: hopssh and its connection keep running in the tray
    /// (the Dock on macOS).
    Hide,
    /// Quit: a Linux desktop with no tray host has no way back to the window.
    Quit,
    /// Leave the window open: the tray could not be checked.
    Keep,
}

/// What closing the main window does on this OS. macOS and Windows always hide,
/// since the Dock or the notification area brings the window back. Linux
/// depends on the tray host.
fn close_action_on(os: &str, tray: TrayHost) -> CloseAction {
    match os {
        "windows" | "macos" => CloseAction::Hide,
        "linux" => match tray {
            TrayHost::Present => CloseAction::Hide,
            TrayHost::Absent => CloseAction::Quit,
            TrayHost::Unknown => CloseAction::Keep,
        },
        _ => CloseAction::Quit,
    }
}

/// Whether a launch with --start-minimized may keep the window hidden: only
/// where closing hides it, so that something brings the window back.
fn may_start_hidden_on(os: &str, tray: TrayHost) -> bool {
    close_action_on(os, tray) == CloseAction::Hide
}

/// Reads the answer to a NameHasOwner call. `true` and `false` are answers. An
/// error or empty output is not.
#[cfg(any(target_os = "linux", test))]
fn status_notifier_answer(output: &str) -> Option<bool> {
    match output.trim() {
        "true" => Some(true),
        "false" => Some(false),
        _ => None,
    }
}

/// Combines the answers for each watcher name. One yes means a tray. A clean no
/// from every name means none. Anything else cannot tell a missing tray from a
/// broken check, so it is Unknown.
#[cfg(any(target_os = "linux", test))]
fn tray_host_from(answers: &[Option<bool>]) -> TrayHost {
    if answers.contains(&Some(true)) {
        TrayHost::Present
    } else if !answers.is_empty() && answers.iter().all(|a| *a == Some(false)) {
        TrayHost::Absent
    } else {
        TrayHost::Unknown
    }
}

/// Runs a command and returns its stdout if it exits successfully within
/// `limit`. A command still running at the limit is killed.
#[cfg(any(target_os = "linux", all(test, unix)))]
fn run_with_timeout(cmd: &mut std::process::Command, limit: std::time::Duration) -> Option<String> {
    use std::io::Read;
    let mut child = cmd
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::null())
        .spawn()
        .ok()?;
    let deadline = std::time::Instant::now() + limit;
    loop {
        if let Some(status) = child.try_wait().ok()? {
            if !status.success() {
                return None;
            }
            let mut out = String::new();
            child.stdout.take()?.read_to_string(&mut out).ok()?;
            return Some(out);
        }
        if std::time::Instant::now() >= deadline {
            let _ = child.kill();
            let _ = child.wait();
            return None;
        }
        std::thread::sleep(std::time::Duration::from_millis(10));
    }
}

/// Linux: what the session bus says about a tray host (a StatusNotifier
/// watcher), asked at each close and each Settings open, not cached: a tray host
/// can start after hopssh did. Bounded, so a stuck bus cannot hang the close.
#[cfg(target_os = "linux")]
fn status_notifier_on_bus() -> TrayHost {
    let answers: Vec<Option<bool>> = [
        "org.kde.StatusNotifierWatcher",
        "org.freedesktop.StatusNotifierWatcher",
    ]
    .iter()
    .map(|name| {
        run_with_timeout(
            std::process::Command::new("dbus-send")
                .args([
                    "--session",
                    "--print-reply=literal",
                    "--dest=org.freedesktop.DBus",
                    "/org/freedesktop/DBus",
                    "org.freedesktop.DBus.NameHasOwner",
                ])
                .arg(format!("string:{name}")),
            std::time::Duration::from_secs(1),
        )
        .and_then(|out| status_notifier_answer(&out))
    })
    .collect();
    tray_host_from(&answers)
}

/// Off Linux the tray question is not asked: closing does not depend on it.
#[cfg(not(target_os = "linux"))]
fn status_notifier_on_bus() -> TrayHost {
    TrayHost::Unknown
}

/// The tray's quit item: "Exit" on Windows, where the notification-area menu
/// uses that word, and "Quit" on macOS and Linux.
fn quit_label_for(os: &str) -> &'static str {
    if os == "windows" {
        "Exit hopssh"
    } else {
        "Quit hopssh"
    }
}

/// What closing the main window does on this desktop.
fn close_action_here() -> CloseAction {
    close_action_on(std::env::consts::OS, status_notifier_on_bus())
}

/// Whether a launch with --start-minimized may keep the window hidden here.
fn start_hidden_here() -> bool {
    may_start_hidden_on(std::env::consts::OS, status_notifier_on_bus())
}

/// A desktop with no tray quits on close. Record that the next launch should
/// say why, unless the notice was already shown once.
#[cfg(any(not(target_os = "macos"), test))]
fn mark_no_tray_notice(prefs: &mut DesktopPrefs) {
    if !prefs.no_tray_notice_said {
        prefs.no_tray_notice_pending = true;
    }
}

/// True once per notice: the first call after `mark_no_tray_notice` shows it,
/// and every later call is quiet.
fn take_pending_no_tray_notice(prefs: &mut DesktopPrefs) -> bool {
    let show = prefs.no_tray_notice_pending && !prefs.no_tray_notice_said;
    prefs.no_tray_notice_pending = false;
    if show {
        prefs.no_tray_notice_said = true;
    }
    show
}

/// Closing on a desktop with no tray quits hopssh. Record the notice before
/// the quit, so the next launch can say why.
#[cfg(not(target_os = "macos"))]
fn quit_without_tray() {
    let mut prefs = read_desktop_prefs();
    mark_no_tray_notice(&mut prefs);
    if let Err(e) = write_desktop_prefs(&prefs) {
        log::warn!("could not record the no-tray notice: {e}");
    }
}

/// The frontend asks once on launch. True means: show the notice now.
#[tauri::command]
fn take_no_tray_notice() -> bool {
    let mut prefs = read_desktop_prefs();
    let show = take_pending_no_tray_notice(&mut prefs);
    if show {
        if let Err(e) = write_desktop_prefs(&prefs) {
            log::warn!("could not save that the no-tray notice was shown: {e}");
        }
    }
    show
}

/// Settings asks what the window's close button does here: "tray" (hides to the
/// tray), "quit", or "unknown" (the tray could not be checked, so the window
/// stays open).
#[tauri::command]
fn close_behaviour() -> &'static str {
    close_behaviour_word(close_action_here())
}

fn close_behaviour_word(action: CloseAction) -> &'static str {
    match action {
        CloseAction::Hide => "tray",
        CloseAction::Quit => "quit",
        CloseAction::Keep => "unknown",
    }
}

/// Run the macOS one-line installer in a fresh Terminal window so
/// the user sees progress + can enter their admin password. The
/// install-mac.sh script (since v0.10.73) does sudo-validate
/// upfront, refreshes /usr/local/bin/hop-agent for system-mode
/// users, and SIGKILL+relaunches hopssh.app at the end — so this
/// IS a one-click in-app updater. Replaces the old "Open install
/// instructions" button which sent users to hopssh.com homepage.
///
/// Why osascript+Terminal instead of running the script directly
/// from this process: the script kills the running hopssh-desktop
/// (us!) mid-execution. If we ran it as a child of this process,
/// our SIGKILL would also kill the install. Decoupling via Terminal
/// means the install survives our own death.
/// Cross-platform updater entry point. macOS still goes through
/// Terminal+install-mac.sh (in-place upgrade). Linux + Windows open
/// the dashboard's /download page in the user's default browser —
/// they re-grab the latest .deb / .msi and run their package
/// manager. We can't do an in-place upgrade on Linux without writing
/// to /usr/lib/hopssh which needs sudo (so a graphical pkexec prompt),
/// and the user's package manager is the right ownership boundary
/// anyway. Windows similarly: a fresh .msi run by the user is the
/// least-surprise upgrade path until we wire signed Tauri auto-update.
#[tauri::command]
fn install_update(app: AppHandle, endpoint: Option<String>) -> Result<(), String> {
    let base = resolve_update_base(endpoint.as_deref())?;
    #[cfg(target_os = "macos")]
    {
        // Order matters here. `activate` is what brings Terminal.app to the
        // front — and if Terminal isn't already running, it launches it
        // with a default empty window. If we then call `do script`, that
        // opens a SECOND window for the actual command, leaving the user
        // staring at two Terminal windows when they expected one.
        //
        // Putting `do script` FIRST means Terminal launches with the
        // command-running window as its initial window. The trailing
        // `activate` then just brings the existing window to the front
        // without spawning a duplicate.
        // The installer runs as root, so it is fetched over https only. A
        // plain-http control plane gets its download page, as Linux and Windows do.
        let Some(command) = macos_installer_command(&base) else {
            return open_url_with_fallback(app, &format!("{base}/download"));
        };
        let cmd = format!(
            r#"tell application "Terminal"
    do script "{command}"
    activate
end tell"#
        );
        let output = std::process::Command::new("osascript")
            .arg("-e")
            .arg(cmd)
            .output()
            .map_err(|e| format!("osascript spawn failed: {e}"))?;
        if !output.status.success() {
            return Err(format!(
                "osascript failed: {}",
                String::from_utf8_lossy(&output.stderr)
            ));
        }
        Ok(())
    }
    #[cfg(not(target_os = "macos"))]
    {
        open_url_with_fallback(app, &format!("{base}/download"))
    }
}

/// The control plane an update comes from when the desktop is enrolled
/// nowhere. Named once so the fallback is easy to find.
const HOSTED_CONTROL_PLANE: &str = "https://hopssh.com";

/// Checks an update endpoint and returns it without trailing slashes. It
/// must be a plain http(s) base URL: no spaces, quotes, shell characters,
/// userinfo, query or fragment. The endpoint comes from the agent's
/// enrollment record and ends up in the macOS installer command, so a
/// value that fails here is never used for a request or a command.
fn update_base(endpoint: &str) -> Result<String, String> {
    const MAX_LEN: usize = 2048;
    let refuse = || format!("update endpoint is not a plain http(s) address: {endpoint:?}");
    if endpoint.len() > MAX_LEN
        || !(endpoint.starts_with("https://") || endpoint.starts_with("http://"))
        || !endpoint
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"-._:/[]".contains(&b))
    {
        return Err(refuse());
    }
    let rest = endpoint.split_once("://").map(|(_, r)| r).unwrap_or("");
    let authority = rest.split('/').next().unwrap_or("");
    let (host, port) = if let Some(v6) = authority.strip_prefix('[') {
        let (addr, after) = v6.split_once(']').ok_or_else(refuse)?;
        if after.is_empty() {
            (addr, None)
        } else {
            (addr, Some(after.strip_prefix(':').ok_or_else(refuse)?))
        }
    } else {
        match authority.split_once(':') {
            Some((h, p)) => (h, Some(p)),
            None => (authority, None),
        }
    };
    let host_ok = if authority.starts_with('[') {
        !host.is_empty()
            && host
                .bytes()
                .all(|b| b.is_ascii_hexdigit() || b == b':' || b == b'.')
    } else {
        !host.is_empty()
            && host
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'.' || b == b'_')
    };
    // map_or, not is_none_or: the crate declares Rust 1.77.
    let port_ok = port.map_or(true, |p| p.parse::<u16>().is_ok());
    if !host_ok || !port_ok {
        return Err(refuse());
    }
    Ok(endpoint.trim_end_matches('/').to_string())
}

/// The base the update check and the install use. No endpoint, or an empty
/// one, means hopssh.com; anything else must pass update_base.
fn resolve_update_base(endpoint: Option<&str>) -> Result<String, String> {
    match endpoint {
        Some(e) if !e.trim().is_empty() => update_base(e),
        _ => Ok(HOSTED_CONTROL_PLANE.to_string()),
    }
}

/// The URL the update check reads: `<base>/version`.
fn version_url(endpoint: &str) -> Result<String, String> {
    Ok(format!("{}/version", update_base(endpoint)?))
}

/// The shell command the macOS installer runs in Terminal. The base has
/// passed update_base, so it has no quote and no shell character to break
/// out of the single quotes.
#[cfg(any(target_os = "macos", test))]
fn install_script_command(base: &str) -> String {
    format!("curl -fsSL '{base}/install-mac.sh' | bash")
}

/// The macOS installer command, or None unless the base is https. The script
/// runs as root, so a plain-http fetch would let whoever answers it supply the
/// script.
#[cfg(any(target_os = "macos", test))]
fn macos_installer_command(base: &str) -> Option<String> {
    base.starts_with("https://")
        .then(|| install_script_command(base))
}

/// The minisign public key the desktop updater trusts: the base64 of the whole
/// updater.pub file, which build.rs embeds. None when the file was not next to
/// Cargo.toml at build time, and then in-app updates are off.
const UPDATER_PUBKEY: Option<&str> = option_env!("HOPSSH_UPDATER_PUBKEY");

/// The route the control plane answers with the update: 204 when there is
/// nothing newer, else 200 with the release. The plugin fills in the four
/// variables (target, arch, bundle type, current version).
const UPDATE_ROUTE: &str = "/desktop/update?target={{target}}&arch={{arch}}&bundle={{bundle_type}}&current={{current_version}}";

/// The address the in-app updater asks, or None when in-app updates are off
/// here: no key compiled in, or a plain-http base. The plugin refuses http, and
/// a plain-http control plane keeps the install page. `base` has passed
/// update_base.
fn in_app_update_url(pubkey: Option<&str>, base: &str) -> Option<String> {
    let keyed = pubkey.is_some_and(|k| !k.is_empty());
    (keyed && base.starts_with("https://")).then(|| format!("{base}{UPDATE_ROUTE}"))
}

/// What the WebView learns from desktop_update_check. `in_app` says the signed
/// updater serves this control plane: this app then takes only signed updates
/// from it. `version` is the release it offers, or None when there is nothing
/// newer or the check failed; `error` says why it failed.
#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct DesktopUpdateCheck {
    pub in_app: bool,
    pub version: Option<String>,
    pub error: Option<String>,
}

/// Asks the enrolled control plane for a newer desktop release and keeps it for
/// desktop_update_install. Async on purpose: the plugin's macOS install waits
/// for the main thread, and a sync command runs there.
#[tauri::command]
async fn desktop_update_check(
    app: AppHandle,
    state: State<'_, Arc<AppState>>,
    endpoint: Option<String>,
) -> Result<DesktopUpdateCheck, String> {
    let base = resolve_update_base(endpoint.as_deref())?;
    let Some(address) = in_app_update_url(UPDATER_PUBKEY, &base) else {
        *state.update.lock() = None;
        return Ok(DesktopUpdateCheck {
            in_app: false,
            version: None,
            error: None,
        });
    };
    // From here this app takes only signed updates from this control plane. A
    // failure is an answer, not Err: Settings must know not to fall back to
    // the installer script, whose download nothing signs. A failure keeps the
    // update of the last clean answer: the banner keeps its Install for it.
    match check_signed_update(&app, state.inner(), &address).await {
        Ok(update) => {
            let version = update.as_ref().map(|u| u.version.clone());
            *state.update.lock() = update;
            Ok(DesktopUpdateCheck {
                in_app: true,
                version,
                error: None,
            })
        }
        Err(e) => Ok(DesktopUpdateCheck {
            in_app: true,
            version: None,
            error: Some(e),
        }),
    }
}

/// The plugin's check against `address` (in_app_update_url).
async fn check_signed_update(
    app: &AppHandle,
    state: &Arc<AppState>,
    address: &str,
) -> Result<Option<tauri_plugin_updater::Update>, String> {
    let address: tauri::Url = address
        .parse()
        .map_err(|e| format!("update address is not a URL: {e}"))?;
    let shared = Arc::clone(state);
    let exiting = app.clone();
    let updater = app
        .updater_builder()
        .pubkey(UPDATER_PUBKEY.unwrap_or_default())
        .endpoints(vec![address])
        .map_err(|e| e.to_string())?
        // This replaces the plugin's own hook, so it keeps the cleanup. On
        // Windows the installer runs after this hook and the app exits: the
        // bundled agent must be gone by then.
        .on_before_exit(move || {
            exiting.cleanup_before_exit();
            shared.shutdown_agent();
        })
        .build()
        .map_err(|e| e.to_string())?;
    // The plugin's check has no time limit: a request that stalls would hold the
    // check, and every caller waiting on it, for good. The limit is on the check
    // only; the plugin's download after it is not capped.
    let answer = tokio::time::timeout(SIGNED_CHECK_LIMIT, updater.check())
        .await
        .map_err(|_| "the update check timed out".to_string())?;
    answer.map_err(|e| e.to_string())
}

/// How long the signed update check may take. It is one small request; a
/// longer one is a stall.
const SIGNED_CHECK_LIMIT: std::time::Duration = std::time::Duration::from_secs(30);

/// Installs the update desktop_update_check found, then restarts the app. On a
/// Mac with the background service, the service's agent is refreshed first.
/// The bundled agent is stopped before the restart, so that the new app's agent
/// can bind its ports.
#[tauri::command]
async fn desktop_update_install(
    app: AppHandle,
    state: State<'_, Arc<AppState>>,
) -> Result<(), String> {
    let stored: Option<tauri_plugin_updater::Update> = state.update.lock().clone();
    let update =
        stored.ok_or_else(|| "No update is waiting. Check for updates first.".to_string())?;
    update
        .download_and_install(|_, _| {}, || {})
        .await
        .map_err(|e| e.to_string())?;
    #[cfg(target_os = "macos")]
    {
        // The app is updated already, so a refresh that fails must not fail the update.
        let _ = tauri::async_runtime::spawn_blocking(refresh_background_service).await;
    }
    state.shutdown_agent();
    app.restart()
}

/// The LaunchDaemon that runs the system-mode agent on macOS.
#[cfg(target_os = "macos")]
const SERVICE_PLIST: &str = "/Library/LaunchDaemons/com.hopssh.agent.plist";

/// Where the background service's agent is installed.
const SERVICE_AGENT: &str = "/usr/local/bin/hop-agent";

/// After an in-app update on a Mac with the background service, the service
/// gets the bundled agent, with one admin prompt, unless it has a newer one. A
/// cancelled or failed prompt is logged and is not fatal.
#[cfg(target_os = "macos")]
fn refresh_background_service() {
    if !std::path::Path::new(SERVICE_PLIST).exists() {
        return;
    }
    let Some(agent) = resolve_agent_path() else {
        log::warn!("background service not refreshed: the bundled hop-agent was not found");
        return;
    };
    let limit = std::time::Duration::from_secs(5);
    let app = agent_version(&agent, limit);
    let service = agent_version(std::path::Path::new(SERVICE_AGENT), limit);
    let Some(script) = service_refresh(&agent, app.as_deref(), service.as_deref()) else {
        log::info!(
            "keeping {SERVICE_AGENT} {}: a newer release than the app's",
            service.as_deref().unwrap_or_default()
        );
        return;
    };
    if let Err(e) = run_osascript(&script) {
        log::warn!("background service not refreshed: {e}");
    }
}

/// At launch, on a Mac with the background service: when the service's agent
/// cannot run but the app's can, the service gets the app's agent, with one
/// admin prompt. An update is installed by the code of the app it replaces, so
/// a fix to that step reaches a Mac one release late: the 0.11.36 app copied
/// the agent over the running one and left the service dead. This puts such a
/// Mac right after the update. A cancelled or failed prompt is logged.
#[cfg(target_os = "macos")]
fn repair_background_service() {
    if !std::path::Path::new(SERVICE_PLIST).exists() {
        return;
    }
    let Some(agent) = resolve_agent_path() else {
        return;
    };
    let limit = std::time::Duration::from_secs(5);
    let app = agent_version(&agent, limit);
    let service = agent_version(std::path::Path::new(SERVICE_AGENT), limit);
    if !service_needs_repair(app.as_deref(), service.as_deref()) {
        return;
    }
    log::warn!(
        "{SERVICE_AGENT} does not run: putting the app's agent {} in its place",
        app.as_deref().unwrap_or_default()
    );
    if let Err(e) = run_osascript(&build_service_refresh_script(&agent)) {
        log::warn!("background service not repaired: {e}");
    }
}

/// The service's agent needs the app's when it cannot be run (its version
/// cannot be read) and the app's can. When neither runs, a copy would not help.
#[cfg(any(target_os = "macos", test))]
fn service_needs_repair(app: Option<&str>, service: Option<&str>) -> bool {
    app.is_some() && service.is_none()
}

/// The command that puts `agent` in the service's place and restarts the
/// service. None when the service's agent is a newer release: the rule
/// keeps_service_agent applies here as it does in convert_script and
/// install-mac.sh.
#[cfg(any(target_os = "macos", test))]
fn service_refresh(
    agent: &std::path::Path,
    app: Option<&str>,
    service: Option<&str>,
) -> Option<String> {
    if keeps_service_agent(app, service) {
        return None;
    }
    Some(build_service_refresh_script(agent))
}

/// The shell step that puts the agent at `source` (already quoted for the
/// shell) in the service's place: a copy to a new file beside it, signed
/// ad-hoc, then renamed over the old one.
///
/// Never `cp` over the old file. That writes the new bytes into the file the
/// running agent was started from, and the kernel keeps the old binary's code
/// signature for it: every start of the new agent then fails with "load code
/// signature error 2" and launchd gives up (OS_REASON_CODESIGNING) — the MBP
/// incidents of 2026-12-10 and 2026-12-14. A rename makes it a new file, with
/// a signature of its own. Same rule as install-mac.sh and `hop-agent update`.
fn replace_service_agent(source: &str) -> String {
    replace_agent_at(source, SERVICE_AGENT)
}

/// replace_service_agent for the agent at `dest`, a path with no characters
/// the shell would read (a test's folder).
fn replace_agent_at(source: &str, dest: &str) -> String {
    format!("cp {source} {dest}.new && codesign --force --sign - {dest}.new && mv -f {dest}.new {dest}")
}

/// The osascript source that puts `agent` in the service's place
/// (replace_service_agent) and restarts the service, with one admin prompt.
/// The path is quoted for the shell, then for AppleScript.
#[cfg(any(target_os = "macos", test))]
fn build_service_refresh_script(agent: &std::path::Path) -> String {
    let shell = format!(
        "{} && launchctl kickstart -k system/com.hopssh.agent",
        replace_service_agent(&shell_single_quote(&agent.display().to_string()))
    );
    let applescript = shell.replace('\\', "\\\\").replace('"', "\\\"");
    format!(r#"do shell script "{applescript}" with administrator privileges"#)
}

/// `s` as one shell word in single quotes. A quote in `s` becomes '\''.
#[cfg(any(target_os = "macos", test))]
fn shell_single_quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', r"'\''"))
}

/// Cross-platform URL-open with Linux fallback chain.
///
/// On macOS + Windows, delegate to tauri-plugin-opener (the platform
/// default-browser handler is reliable). On Linux, xdg-open is
/// commonly broken on Ubuntu + snap firefox setups: when
/// `~/.config/mimeapps.list` doesn't exist AND `xdg-settings get
/// default-web-browser` returns nothing, xdg-open exits 0 without
/// actually launching anything. Detect that case and fall through to
/// direct browser invocation in priority order.
///
/// This is the function frontend should call (via the
/// `open_external_url` Tauri command) for any URL we WANT the user to
/// see — device-flow verification URL, /download page, dashboard
/// links. Browser-open silent failures used to leave users staring at
/// a "We opened a browser tab" message with nothing happening. Now:
/// either xdg-open works, or we directly launch firefox / chromium /
/// chrome / brave / vivaldi (whichever is installed first), or as a
/// last resort we return an error so the JS layer can surface a
/// "couldn't open browser, copy this URL" UI.
#[cfg(target_os = "linux")]
fn open_url_with_fallback(_app: AppHandle, url: &str) -> Result<(), String> {
    // First, check if a default browser is registered. If yes, trust
    // xdg-open (the most common case on properly-configured desktops).
    let xdg_settings_ok = std::process::Command::new("xdg-settings")
        .args(["get", "default-web-browser"])
        .output()
        .ok()
        .map(|o| o.status.success() && !o.stdout.is_empty() && o.stdout != b"\n")
        .unwrap_or(false);

    if xdg_settings_ok {
        // Standard path: xdg-open will route to the registered handler.
        use tauri_plugin_opener::OpenerExt;
        if _app.opener().open_url(url, None::<&str>).is_ok() {
            return Ok(());
        }
    }

    // Fallback chain: try common Linux browsers directly. Stop at the
    // first one that spawns successfully (we can't easily detect window
    // visibility, but a successful spawn is much better than xdg-open's
    // silent exit-0). This preserves the user's choice when a browser
    // IS installed and registered, and only kicks in for the
    // "no default browser" failure mode.
    let candidates = [
        "firefox",
        "firefox-esr",
        "chromium",
        "chromium-browser",
        "google-chrome",
        "brave-browser",
        "vivaldi",
        // snap firefox sometimes needs to be invoked differently
        "/snap/bin/firefox",
    ];
    for browser in candidates.iter() {
        if std::process::Command::new(browser)
            .arg(url)
            // Detach: the browser should outlive a quick-spawn caller.
            // setsid puts it in its own session group; we don't wait on it.
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::null())
            .stderr(std::process::Stdio::null())
            .spawn()
            .is_ok()
        {
            log::info!("opened {url} via direct browser invocation: {browser}");
            return Ok(());
        }
    }

    Err(format!(
        "could not open {url}: xdg-open is not configured and no installed browser was found (tried: firefox, chromium, chrome, brave, vivaldi). Copy the URL manually to open it."
    ))
}

#[cfg(any(target_os = "macos", target_os = "windows"))]
fn open_url_with_fallback(app: AppHandle, url: &str) -> Result<(), String> {
    use tauri_plugin_opener::OpenerExt;
    app.opener()
        .open_url(url, None::<&str>)
        .map_err(|e| format!("failed to open browser to {url}: {e}"))
}

/// Tauri command exposing open_url_with_fallback to the JS layer.
/// Frontend calls this for any URL it wants to open in the user's
/// browser (device-flow verification, /download, dashboard links).
/// On Linux, falls through to direct browser invocation if xdg-open
/// is misconfigured (Ubuntu + snap firefox without
/// ~/.config/mimeapps.list — common case).
///
/// URL-injection safety: validate scheme is http(s) before invoking.
#[tauri::command]
fn open_external_url(app: AppHandle, url: String) -> Result<(), String> {
    if !url.starts_with("http://") && !url.starts_with("https://") {
        return Err(format!("refusing to open non-http(s) URL: {url}"));
    }
    open_url_with_fallback(app, &url)
}

/// Phase GG (v0.10.99): open Console.app pointing at the agent's log
/// file so users can diagnose connection issues without dropping into
/// Terminal. System-mode writes to `/var/log/hop-agent.log`; bundled
/// mode writes to the .app's stderr → Console.app's "default" shows
/// it under the hopssh process. We try the system-mode path first; if
/// the file doesn't exist (bundled mode), fall back to opening Console
/// without a target so the user can filter manually.
/// Cross-platform agent-logs viewer.
/// - macOS: open Console.app pointing at /var/log/hop-agent.log when
///   in system mode, or just open Console (filter manually) in bundled
///   mode where the agent's stderr lands in the .app's stderr.
/// - Linux: open the agent's config directory in the file manager.
///   The bundled hop-agent's stderr goes through the .app's stderr
///   to journalctl --user (when launched via .desktop unit). We can't
///   easily open journalctl in a viewer, so we surface the config dir
///   instead — that's where forensic dumps (stuck-state-*.txt,
///   watcher-stuck-*.txt, renewal-stuck-*.txt) land if any watchdog
///   trips. Power users can also `journalctl --user -t hopssh.desktop`
///   from a terminal.
/// - Windows: open the agent's config directory in Explorer. Same
///   reasoning as Linux — forensic dumps live there.
#[tauri::command]
fn open_agent_logs(_app: AppHandle) -> Result<(), String> {
    #[cfg(target_os = "macos")]
    {
        let system_log = "/var/log/hop-agent.log";
        let mut cmd = std::process::Command::new("open");
        cmd.arg("-a").arg("Console");
        if std::path::Path::new(system_log).exists() {
            cmd.arg(system_log);
        }
        let output = cmd
            .output()
            .map_err(|e| format!("open Console failed: {e}"))?;
        if !output.status.success() {
            return Err(format!(
                "open Console failed: {}",
                String::from_utf8_lossy(&output.stderr)
            ));
        }
        Ok(())
    }
    #[cfg(not(target_os = "macos"))]
    {
        // Resolve the user-mode config dir the same way internal/client
        // does on this platform: $XDG_CONFIG_HOME/hopssh on Linux,
        // %APPDATA%\hopssh on Windows.
        let config_dir: std::path::PathBuf;
        #[cfg(target_os = "linux")]
        {
            let base = std::env::var("XDG_CONFIG_HOME")
                .ok()
                .filter(|s| !s.is_empty())
                .map(std::path::PathBuf::from)
                .or_else(|| {
                    std::env::var("HOME")
                        .ok()
                        .map(|h| std::path::PathBuf::from(h).join(".config"))
                })
                .ok_or_else(|| "neither XDG_CONFIG_HOME nor HOME is set".to_string())?;
            config_dir = base.join("hopssh");
        }
        #[cfg(target_os = "windows")]
        {
            let base = std::env::var("APPDATA")
                .map_err(|_| "APPDATA env var not set".to_string())?;
            config_dir = std::path::PathBuf::from(base).join("hopssh");
        }
        if !config_dir.exists() {
            return Err(format!(
                "agent config directory does not exist yet at {}",
                config_dir.display()
            ));
        }
        // tauri-plugin-opener.open_path delegates to xdg-open on Linux
        // and ShellExecute on Windows — same path that opens the
        // device-flow verification URL.
        use tauri_plugin_opener::OpenerExt;
        _app.opener()
            .open_path(config_dir.display().to_string(), None::<&str>)
            .map_err(|e| format!("failed to open file manager: {e}"))?;
        Ok(())
    }
}

/// Phase II.3 (v0.11.3): open the dashboard's xterm.js terminal page
/// for a peer in a NEW Tauri webview window. Replaces the Phase II
/// osascript SSH path entirely — that was a stopgap. The dashboard
/// already serves the full WebSocket-to-PTY terminal at
/// /terminal/{networkId}/{nodeId}; this just points a new webview at
/// it. Cookie storage is shared across Tauri webviews in the same
/// app — first open prompts dashboard login; subsequent opens reuse
/// the persisted session. Cross-platform: works on Linux + Windows
/// when those builds land (no macOS-specific code here).
///
/// Inputs validated to prevent open-redirect and URL injection:
///  - endpoint: must start with http:// or https://
///  - network_id, node_id: must look like UUIDs (hex + dashes only)
///  - hostname: percent-encoded into the `h=` query parameter so
///    spaces / special chars in `os.Hostname()` output don't break
///    the URL (e.g. "Yavor's-MBP.local" would have an apostrophe).
#[tauri::command]
async fn open_terminal_webview(
    app: tauri::AppHandle,
    endpoint: String,
    network_id: String,
    node_id: String,
    hostname: String,
) -> Result<(), String> {
    if !endpoint.starts_with("https://") && !endpoint.starts_with("http://") {
        return Err("invalid endpoint (must start with http:// or https://)".into());
    }
    if !is_uuid_like(&network_id) {
        return Err("invalid networkId".into());
    }
    if !is_uuid_like(&node_id) {
        return Err("invalid nodeId".into());
    }

    // Build URL: <endpoint>/terminal/<networkId>/<nodeId>?h=<hostname>
    let base = format!(
        "{}/terminal/{}/{}",
        endpoint.trim_end_matches('/'),
        network_id,
        node_id
    );
    let url = tauri::Url::parse_with_params(&base, &[("h", hostname.as_str())])
        .map_err(|e| format!("url parse failed: {e}"))?;

    let label = format!("terminal-{}", node_id);
    let title = format!("Terminal — {}", hostname);

    // If a terminal window for this peer is already open, just bring
    // it to focus. This dedup covers the common case where the user
    // clicks "Terminal" twice without realizing the first window is
    // already up behind the main app window.
    if let Some(existing) = app.get_webview_window(&label) {
        existing.show().map_err(|e| e.to_string())?;
        existing.set_focus().map_err(|e| e.to_string())?;
        return Ok(());
    }

    tauri::WebviewWindowBuilder::new(
        &app,
        &label,
        tauri::WebviewUrl::External(url),
    )
    .title(&title)
    .inner_size(960.0, 640.0)
    .min_inner_size(640.0, 400.0)
    .resizable(true)
    .focused(true)
    .build()
    .map_err(|e| e.to_string())?;
    // A shown terminal window is a shown window: the Dock entry goes with it.
    sync_dock_policy(&app, main_window_visible(&app), None);

    Ok(())
}

/// Validate that a string looks like a UUID — hex digits + dashes,
/// length 36, in the canonical 8-4-4-4-12 layout. The agent + server
/// always issue node/network IDs in this shape; we use this as a
/// lightweight injection guard before formatting them into a URL.
fn is_uuid_like(s: &str) -> bool {
    if s.len() != 36 {
        return false;
    }
    for (i, c) in s.chars().enumerate() {
        let want_dash = i == 8 || i == 13 || i == 18 || i == 23;
        if want_dash {
            if c != '-' {
                return false;
            }
        } else if !c.is_ascii_hexdigit() {
            return false;
        }
    }
    true
}

/// Phase GG (v0.10.99): one-click diagnostic info dump for support
/// tickets. Returns a short plain-text summary of the agent's current
/// state (version, commit, run mode, hostname, OS, enrollments) the
/// user can paste into a bug report. NOT a full log dump — that's
/// `open_agent_logs`. This is for "I can't connect to my home
/// network" / "the icon won't go green" kinds of reports where
/// version + run mode + cert status + endpoint cover most root cause.
///
/// All data here is already visible in the UI; this command just
/// concatenates it into a copyable block so the user doesn't have to
/// click around to compose it.
#[tauri::command]
async fn copy_diagnostic_info(
    state: tauri::State<'_, Arc<AppState>>,
) -> Result<String, String> {
    let endpoint = state
        .endpoint
        .lock()
        .as_ref()
        .map(|e| e.host.clone())
        .unwrap_or_default();
    if endpoint.is_empty() {
        return Err("agent endpoint not yet available".into());
    }
    let token = state
        .endpoint
        .lock()
        .as_ref()
        .map(|e| e.token.clone())
        .unwrap_or_default();
    let url = format!("http://{}/local/status", endpoint);
    let client = reqwest::Client::builder()
        .timeout(std::time::Duration::from_secs(3))
        .build()
        .map_err(|e| e.to_string())?;
    let resp = client
        .get(&url)
        .header("Authorization", format!("Bearer {}", token))
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(format!("HTTP {}", resp.status()));
    }
    let body = resp.text().await.map_err(|e| e.to_string())?;

    // Parse just enough to summarize. Keep the JSON compact in the
    // output too — paste-friendly + complete.
    #[derive(serde::Deserialize)]
    struct StatusResp {
        version: String,
        commit: String,
        os: String,
        arch: String,
        #[serde(rename = "runMode", default)]
        run_mode: String,
        #[serde(default)]
        hostname: String,
        #[serde(default)]
        enrollments: Vec<EnrollmentSummary>,
    }
    #[derive(serde::Deserialize)]
    struct EnrollmentSummary {
        name: String,
        endpoint: String,
        #[serde(default)]
        connected: bool,
        #[serde(rename = "certExpiresIn", default)]
        cert_expires_in: String,
        #[serde(rename = "peersDirect", default)]
        peers_direct: u32,
        #[serde(rename = "peersRelayed", default)]
        peers_relayed: u32,
        #[serde(rename = "lastError", default)]
        last_error: String,
    }
    let s: StatusResp = serde_json::from_str(&body).map_err(|e| e.to_string())?;

    let mut out = String::new();
    out.push_str(&format!("hopssh diagnostic info\n"));
    out.push_str(&format!("======================\n"));
    out.push_str(&format!("agent: {} ({}) on {}/{}\n", s.version, s.commit, s.os, s.arch));
    if !s.hostname.is_empty() {
        out.push_str(&format!("device: {}\n", s.hostname));
    }
    if !s.run_mode.is_empty() {
        out.push_str(&format!("run mode: {}\n", s.run_mode));
    }
    out.push_str(&format!("\nenrollments ({}):\n", s.enrollments.len()));
    for e in &s.enrollments {
        out.push_str(&format!(
            "  - {} @ {}: connected={} peers={}direct/{}relayed cert={}{}\n",
            e.name,
            e.endpoint,
            e.connected,
            e.peers_direct,
            e.peers_relayed,
            if e.cert_expires_in.is_empty() {
                "?".to_string()
            } else {
                format!("expires in {}", e.cert_expires_in)
            },
            if e.last_error.is_empty() {
                String::new()
            } else {
                format!(" lastError={}", e.last_error)
            },
        ));
    }
    Ok(out)
}

/// Fetch `<endpoint>/version` from a Rust HTTP client so the WebView's
/// CSP / CORS doesn't gate the manual update check. The control plane
/// at hopssh.com responds 200 to a direct `curl` but doesn't include
/// `Access-Control-Allow-Origin: tauri://localhost`, so the WebView
/// blocks the response. Routing through Rust bypasses both layers.
#[tauri::command]
async fn check_remote_version(endpoint: String) -> Result<String, String> {
    let url = version_url(&endpoint)?;
    let client = reqwest::Client::builder()
        .timeout(std::time::Duration::from_secs(10))
        .build()
        .map_err(|e| e.to_string())?;
    let resp = client.get(&url).send().await.map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(format!("HTTP {}", resp.status()));
    }
    let body = resp.text().await.map_err(|e| e.to_string())?;
    remote_version(&body, &desktop_platform())
}

/// This build's platform as `/version`'s "desktop" names it, and as the
/// stable installer names carry it: "macos-aarch64", "windows-x86_64",
/// "linux-aarch64", ...
fn desktop_platform() -> String {
    format!("{}-{}", std::env::consts::OS, std::env::consts::ARCH)
}

/// The version an update would install, from the body of `/version`
/// (distribution.go::Version): {"version", "current", "desktop"}.
/// "version" is the newest release with the Go binaries; "desktop" names,
/// per platform, the newest with every installer of the app for it: on a
/// Mac what Install gets (install-mac.sh), elsewhere what /download
/// offers. They differ while only part of a release is up, and when one
/// platform's build failed; reading "version" offered an update whose
/// Install put the same app back. A platform "desktop" leaves out has no
/// release to update to: "" (no offer). Control planes up to v0.11.34
/// send no "desktop" at all.
fn remote_version(body: &str, platform: &str) -> Result<String, String> {
    #[derive(serde::Deserialize)]
    struct VersionResp {
        version: String,
        #[serde(default)]
        desktop: Option<std::collections::HashMap<String, String>>,
    }
    let parsed: VersionResp = serde_json::from_str(body).map_err(|e| e.to_string())?;
    match parsed.desktop {
        Some(per_platform) => Ok(per_platform.get(platform).cloned().unwrap_or_default()),
        None => Ok(parsed.version),
    }
}

/// Tauri command: persist "Keep hopssh in the Dock" and apply it at once.
/// On: the Dock icon appears now, and stays when the window closes. Off:
/// the Dock icon stays only while a window is open.
#[tauri::command]
fn set_keep_in_dock(app: AppHandle, enabled: bool) -> Result<(), String> {
    let mut prefs = read_desktop_prefs();
    prefs.keep_in_dock = enabled;
    write_desktop_prefs(&prefs)?;
    sync_dock_policy(&app, main_window_visible(&app), None);
    Ok(())
}

#[tauri::command]
fn set_tray_tooltip(app: AppHandle, tooltip: String) -> Result<(), String> {
    if let Some(tray) = app.tray_by_id("main") {
        tray.set_tooltip(Some(&tooltip)).map_err(|e| e.to_string())?;
    }
    Ok(())
}

// ============================================================
// Phase Y (v0.10.90): "Open hopssh on login" plumbing.
//
// `get_start_at_login` returns the ACTUAL on-disk state via the
// tauri-plugin-autostart plugin (`is_enabled()` reads
// ~/Library/LaunchAgents/<bundle-id>.plist existence on macOS).
// This is the source of truth — if the user manually deletes the
// LaunchAgent or removes hopssh from System Settings → Login Items,
// the UI reflects reality the next time it queries.
//
// `set_start_at_login` (a) persists the user's intent in
// desktop-prefs.json, (b) sets `start_at_login_explicit=true` so
// future convert_to_system_service calls don't override the user's
// choice, and (c) drives the plugin to write or remove the
// LaunchAgent file so the actual on-disk state matches.
//
// `sync_autostart_with_pref` is the helper used by setup() (F4) and
// convert_to_system_service (F5) to bring the plugin into agreement
// with the persisted pref. It's idempotent — only acts when the
// states differ.
// ============================================================

#[tauri::command]
fn get_start_at_login(app: AppHandle) -> bool {
    use tauri_plugin_autostart::ManagerExt;
    // Source of truth: actual LaunchAgent file presence on disk.
    // The pref file holds intent; if they ever drift (manual removal
    // via System Settings, etc.) the UI shows reality.
    app.autolaunch().is_enabled().unwrap_or(false)
}

#[tauri::command]
fn set_start_at_login(app: AppHandle, enabled: bool) -> Result<(), String> {
    let mut prefs = read_desktop_prefs();
    prefs.start_at_login = enabled;
    prefs.start_at_login_explicit = true;
    write_desktop_prefs(&prefs)?;
    sync_autostart_with_pref(&app, enabled)
}

/// Bring the tauri-plugin-autostart plugin's actual LaunchAgent state
/// into agreement with the requested pref. Idempotent — only mutates
/// when the states differ.
///
/// Used by:
/// - setup() (F4): on every .app launch, sync the persisted pref
///   to the actual LaunchAgent state. Self-healing layer for cases
///   where the user removed the LaunchAgent via System Settings.
/// - convert_to_system_service (F5): the first time the user opts
///   into "Keep connected in the background", auto-enable autostart so the
///   tray appears on next login (the user's mental model: "always-on
///   hopssh" includes the GUI).
/// - set_start_at_login (F3): direct user toggle from Settings.
fn sync_autostart_with_pref(app: &AppHandle, want_enabled: bool) -> Result<(), String> {
    use tauri_plugin_autostart::ManagerExt;
    let mgr = app.autolaunch();
    let is_enabled = mgr.is_enabled().map_err(|e| e.to_string())?;
    if want_enabled && !is_enabled {
        mgr.enable().map_err(|e| e.to_string())?;
        log::info!("autostart: enabled (LaunchAgent registered)");
    } else if !want_enabled && is_enabled {
        mgr.disable().map_err(|e| e.to_string())?;
        log::info!("autostart: disabled (LaunchAgent removed)");
    }
    Ok(())
}

#[derive(Serialize)]
pub struct InstallStatus {
    pub system_service: bool, // /Library/LaunchDaemons/com.hopssh.agent.plist exists
    pub cli_symlink: bool,    // /usr/local/bin/hop exists and points at our bundle
}

/// One-shot probe of admin-installed integrations. JS uses this to
/// decide whether to render the Settings → Install / Uninstall buttons.
#[tauri::command]
fn install_status() -> InstallStatus {
    InstallStatus {
        system_service: std::path::Path::new("/Library/LaunchDaemons/com.hopssh.agent.plist").exists(),
        cli_symlink: std::path::Path::new("/usr/local/bin/hop").exists(),
    }
}

/// Install hop-agent as a launchd system daemon. Triggers a single
/// admin-prompt via osascript; on consent, the bundled hop-agent runs
/// `install` (which writes the plist + bootstraps it). After this
/// the agent runs as root and survives across user logouts.
///
/// macOS only — no-op on other platforms.
#[tauri::command]
fn install_system_service(_app: AppHandle) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        // Quote-safe: osascript "do shell script" requires single-line
        // quoted POSIX path. We trust resolve_agent_path's output (no
        // user input).
        let script = format!(
            r#"do shell script "'{}' install" with administrator privileges"#,
            agent.display()
        );
        return run_osascript(&script).map(|out| {
            if out.trim().is_empty() {
                "system service installed".to_string()
            } else {
                out
            }
        });
    }
    #[cfg(target_os = "windows")]
    {
        // Stage 5 — Windows desktop foundation. Elevation via UAC:
        // PowerShell's Start-Process -Verb RunAs invokes the bundled
        // hop-agent.exe with admin rights. The agent's existing Windows
        // service-install path (internal/client/service_windows.go via
        // svc/mgr) creates the SCM service on consent; UAC denial
        // returns the agent unrun, surfaced here as an error.
        //
        // STATUS: foundation only — verified buildable, NOT verified on
        // a real Windows machine. Tracking as known-untested in the
        // commit body. `hop-agent install` itself is production-tested
        // on Windows (used by `hop-agent install` from a console).
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        return run_windows_elevated(&agent, "install");
    }
    #[cfg(not(any(target_os = "macos", target_os = "windows")))]
    {
        Err("install_system_service: not yet implemented on Linux (use `sudo hop-agent install` from a terminal)".to_string())
    }
}

/// Uninstall the system service (mirror of install_system_service).
#[tauri::command]
fn uninstall_system_service(_app: AppHandle) -> Result<String, String> {
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        let script = format!(
            r#"do shell script "'{}' uninstall" with administrator privileges"#,
            agent.display()
        );
        return run_osascript(&script).map(|out| {
            if out.trim().is_empty() {
                "system service removed".to_string()
            } else {
                out
            }
        });
    }
    #[cfg(target_os = "windows")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        return run_windows_elevated(&agent, "uninstall");
    }
    #[cfg(not(any(target_os = "macos", target_os = "windows")))]
    {
        Err("uninstall_system_service: not yet implemented on Linux (use `sudo hop-agent uninstall` from a terminal)".to_string())
    }
}

/// Stage 5 — Windows elevation helper. Spawns the named hop-agent
/// subcommand with UAC elevation via PowerShell's Start-Process.
/// Blocks until the elevated process exits; surfaces stderr on
/// failure so the UI can show what went wrong.
///
/// We use PowerShell rather than ShellExecute via WinAPI because
/// PowerShell waits on the elevated process via `-Wait` cleanly,
/// and -PassThru returns the exit code we can branch on. The
/// subprocess is two hops deep (us → powershell.exe → elevated
/// hop-agent.exe), but that's the standard idiom and avoids us
/// needing to link windows-sys for ShellExecuteExW + IsUserAnAdmin.
#[cfg(target_os = "windows")]
fn run_windows_elevated(agent: &std::path::Path, subcommand: &str) -> Result<String, String> {
    // Quote escape: PowerShell single-quoted strings escape ' as ''.
    let agent_str = agent.display().to_string().replace('\'', "''");
    let script = format!(
        "$p = Start-Process -FilePath '{}' -ArgumentList '{}' -Verb RunAs -Wait -PassThru; exit $p.ExitCode",
        agent_str, subcommand
    );
    let output = std::process::Command::new("powershell.exe")
        .args([
            "-NoProfile",
            "-NonInteractive",
            "-ExecutionPolicy",
            "Bypass",
            "-Command",
            &script,
        ])
        .output()
        .map_err(|e| format!("powershell spawn failed: {e}"))?;
    if !output.status.success() {
        return Err(format!(
            "{} failed (exit {}): {}",
            subcommand,
            output.status.code().unwrap_or(-1),
            String::from_utf8_lossy(&output.stderr)
        ));
    }
    Ok(format!("hop-agent {} (Windows SCM) succeeded", subcommand))
}

/// Symlink /usr/local/bin/hop to the bundled hop-agent binary so
/// power users can invoke it from Terminal. Idempotent — overwrites
/// any existing symlink that already points at our bundle, refuses
/// to overwrite a stranger's binary.
#[tauri::command]
fn install_cli_symlink(_app: AppHandle) -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        return Err("install_cli_symlink: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        // Refuse if /usr/local/bin/hop exists and is NOT a symlink
        // pointing at our bundle. Avoids clobbering a user's
        // unrelated `hop` binary.
        let target = std::path::Path::new("/usr/local/bin/hop");
        if target.exists() {
            if let Ok(link) = std::fs::read_link(target) {
                if link != agent {
                    return Err(format!(
                        "/usr/local/bin/hop already exists and points at {} (not our bundle); manual cleanup required",
                        link.display()
                    ));
                }
            } else {
                return Err("/usr/local/bin/hop already exists as a regular file (not a symlink); manual cleanup required".to_string());
            }
        }
        let script = format!(
            r#"do shell script "mkdir -p /usr/local/bin && ln -sf '{}' /usr/local/bin/hop" with administrator privileges"#,
            agent.display()
        );
        run_osascript(&script).map(|_| "/usr/local/bin/hop installed".to_string())
    }
}

/// Build the osascript command for the bundled-→-system "convert"
/// flow. Run with administrator privileges from
/// `convert_to_system_service`. Two steps in one privileged shell so
/// the user sees ONE admin prompt:
///
///   1. cp <bundled hop-agent> /usr/local/bin/hop-agent — gives
///      the launchd plist a stable binary path to point at, decoupled
///      from the .app's bundle. Followed by an ad-hoc re-sign: `cp`
///      drops the signature validity and launchd's AMFI then kills the
///      spawned agent at every start (exit 69, OS_REASON_CODESIGNING) —
///      the 2026-12-10 MBP incident.
///   2. /usr/local/bin/hop-agent install --migrate-from <user-config>
///      — moves enrollments user-mode → /etc/hop-agent, installs the
///      LaunchDaemon, writes the mirror-token file the .app reads.
///
/// Step 1 is left out when `copy` is false: the hop-agent already in
/// /usr/local/bin is a newer release than the app's (see `convert_script`).
///
/// Caller (`convert_to_system_service`) MUST call AppState::shutdown_agent()
/// BEFORE this script runs — otherwise the bundled child still holds
/// UDP :4242 and the new system agent fails to bind. See tripwire test
/// `convert_command_stops_bundled_first_then_admin_prompt`.
fn build_convert_script(
    agent_path: &std::path::Path,
    user_config: &std::path::Path,
    copy: bool,
) -> String {
    let copy_step = if copy {
        format!(
            "{} && ",
            replace_service_agent(&format!("'{}'", agent_path.display()))
        )
    } else {
        String::new()
    };
    format!(
        r#"do shell script "{copy_step}/usr/local/bin/hop-agent install --migrate-from '{0}'" with administrator privileges"#,
        user_config.display()
    )
}

/// The convert script, without taking the service back a release.
/// `hop-agent update` can put `service_agent` (/usr/local/bin/hop-agent)
/// ahead of the app, and while a release's macOS build is uploading, or
/// after it failed, the DMG is the release before. Then the service's
/// agent stays and installs the service. Same rule as install-mac.sh.
fn convert_script(
    agent_path: &std::path::Path,
    service_agent: &std::path::Path,
    user_config: &std::path::Path,
) -> String {
    let limit = std::time::Duration::from_secs(5);
    let app = agent_version(agent_path, limit);
    let service = agent_version(service_agent, limit);
    let keep = keeps_service_agent(app.as_deref(), service.as_deref());
    if keep {
        log::info!(
            "keeping {} {}: the app brings {}, an older release",
            service_agent.display(),
            service.as_deref().unwrap_or_default(),
            app.as_deref().unwrap_or_default()
        );
    }
    build_convert_script(agent_path, user_config, !keep)
}

/// What `<path> version` reports ("hop-agent v0.11.35 (abc1234)" gives
/// "v0.11.35"). None when it can't be run or hasn't exited within
/// `limit`: this runs on the main thread, before the admin prompt.
fn agent_version(path: &std::path::Path, limit: std::time::Duration) -> Option<String> {
    use std::io::Read;
    use std::process::Stdio;
    let mut child = std::process::Command::new(path)
        .arg("version")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .ok()?;
    let deadline = std::time::Instant::now() + limit;
    loop {
        match child.try_wait() {
            Ok(Some(_)) => break,
            Ok(None) if std::time::Instant::now() < deadline => {
                std::thread::sleep(std::time::Duration::from_millis(20))
            }
            _ => {
                let _ = child.kill();
                let _ = child.wait();
                return None;
            }
        }
    }
    let mut out = String::new();
    child.stdout.take()?.read_to_string(&mut out).ok()?;
    out.lines()
        .next()?
        .split_whitespace()
        .nth(1)
        .map(str::to_string)
}

/// A release tag, vX.Y.Z, as numbers. Anything else (a dev build) is None.
fn release_tag(v: &str) -> Option<(u64, u64, u64)> {
    let mut parts = v.strip_prefix('v')?.split('.');
    let mut number = || -> Option<u64> {
        let p = parts.next()?;
        if p.is_empty() || !p.bytes().all(|b| b.is_ascii_digit()) {
            return None;
        }
        p.parse().ok()
    };
    let tag = (number()?, number()?, number()?);
    if parts.next().is_some() {
        return None;
    }
    Some(tag)
}

/// The service's agent stays only when both are releases and the app's
/// is the older one; anything that can't be compared is replaced.
fn keeps_service_agent(app: Option<&str>, service: Option<&str>) -> bool {
    match (app.and_then(release_tag), service.and_then(release_tag)) {
        (Some(a), Some(s)) => a < s,
        _ => false,
    }
}

/// Build the osascript command for the system-→-bundled "revert" flow.
/// Mirror of build_convert_script:
///
///   1. /usr/local/bin/hop-agent uninstall (no --purge — keep configs)
///      stops + unloads the LaunchDaemon, removes the plist + binary.
///   2. Move /etc/hop-agent/enrollments.json + per-enrollment subdirs
///      back into the user's configDir.
///   3. **chown back to the console user**. The username is BAKED IN
///      at command-build time from the calling Tauri process's $USER
///      env var (which IS the console user — Tauri runs as the user).
///      We CANNOT defer to a runtime $SUDO_USER inside the privileged
///      shell because `osascript ... with administrator privileges`
///      uses Apple's SecurityAuthorization framework, NOT sudo —
///      $SUDO_USER is empty there, and $USER is "root". Verified the
///      hard way in v0.10.56: a source-scan tripwire passed, but the
///      runtime chown was a no-op and configs stayed root-owned.
///   4. Remove the stale mirror token + port files so the next launch's
///      try_attach_to_system_agent probe correctly falls through to
///      bundled spawn (instead of trying to TCP-connect to a dead
///      system-agent port).
fn build_revert_script(user_config: &std::path::Path, console_user: &str) -> String {
    let user_config_str = user_config.display();
    format!(
        r#"do shell script "/usr/local/bin/hop-agent uninstall && mkdir -p '{0}' && (cd /etc/hop-agent 2>/dev/null && (cp -R . '{0}/' && rm -rf /etc/hop-agent/* /etc/hop-agent/.[!.]* 2>/dev/null) || true) && rm -rf /etc/hop-agent && chown -R '{1}':staff '{0}' && rm -f '{0}/system-local-api-token' '{0}/system-local-api-port'" with administrator privileges"#,
        user_config_str,
        console_user
    )
}

/// Build the osascript command for `hop-agent uninstall` with the
/// given flag set. Extracted from the Tauri commands so it's
/// directly testable — the flag combos are load-bearing (Reset path
/// MUST keep the binary; Uninstall path MUST remove it; both MUST
/// pass --yes to skip the agent's stdin confirmation prompt, which
/// would hang the osascript-spawned shell). See tripwire tests at
/// the bottom of this file.
fn build_uninstall_script(agent_path: &std::path::Path, remove_binary: bool) -> String {
    let binary_flag = if remove_binary {
        "--remove-binary"
    } else {
        "--remove-binary=false"
    };
    format!(
        r#"do shell script "'{}' uninstall --purge {} --yes" with administrator privileges"#,
        agent_path.display(),
        binary_flag
    )
}

/// Reset hopssh — remove enrollments + certs but leave the binary +
/// system service installed. Equivalent of:
///
///   hop-agent uninstall --purge --remove-binary=false --yes
///
/// One admin prompt; agent restarts back to fresh-install state and
/// can re-enroll immediately. Wires through osascript so the
/// privileged CLI invocation has the same admin-prompt UX as the
/// existing install_system_service / uninstall_cli_symlink commands.
#[tauri::command]
fn reset_hopssh() -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        return Err("reset_hopssh: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        let script = build_uninstall_script(&agent, false);
        run_osascript(&script).map(|out| {
            if out.trim().is_empty() {
                "hopssh reset to fresh-install state".to_string()
            } else {
                out
            }
        })
    }
}

/// Uninstall hopssh — full removal of agent integrations + binary.
/// Equivalent of:
///
///   hop-agent uninstall --purge --remove-binary --yes
///
/// One admin prompt. Cannot remove the running .app from inside
/// itself, so the success message instructs the user to drag
/// /Applications/hopssh.app to the Trash. The UI shows that message
/// in a banner along with a Quit button (calls `quit_app`).
///
/// Phase AA (v0.10.92): also unregister the desktop's own autostart
/// LaunchAgent BEFORE running the privileged uninstall. The agent
/// uninstall (post Phase AA F1) ALSO removes the file via its target
/// list, but calling `autolaunch().disable()` first is more correct:
/// the plugin's API both deletes the file AND unloads it from launchd
/// in a single operation, whereas the agent uninstall just rm's the
/// file. Without `disable()` first, there's a brief window where
/// launchd still has the plist loaded but the file is gone.
#[tauri::command]
fn uninstall_hopssh_full(app: AppHandle) -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        let _ = app;
        return Err("uninstall_hopssh_full: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        // Phase AA: unregister the desktop's own autostart FIRST.
        // tauri-plugin-autostart's disable() removes the LaunchAgent
        // file AND unloads it from launchd. Best-effort — if the
        // plugin can't unload (e.g. file already missing), proceed
        // anyway; the agent uninstall below will rm any leftover.
        {
            use tauri_plugin_autostart::ManagerExt;
            if let Err(e) = app.autolaunch().disable() {
                log::warn!("uninstall: could not disable autostart before agent uninstall: {e} (continuing — agent uninstall will rm any leftover plist)");
            }
        }
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        let script = build_uninstall_script(&agent, true);
        run_osascript(&script).map(|_| {
            "Uninstall complete. Quit hopssh and drag /Applications/hopssh.app to the Trash to finish.".to_string()
        })
    }
}

/// Quit the desktop app. Used by the post-uninstall banner's "Quit"
/// button so the user can complete the macOS uninstall flow (drag .app
/// to Trash) without hunting for the Apple-menu Quit item. Drops AppState,
/// which kills the child hop-agent process via ctrlc handler / RunEvent::Exit.
#[tauri::command]
fn quit_app(app: AppHandle) {
    app.exit(0);
}

/// Convert from "bundled" mode (the .app spawns its own hop-agent
/// child) to "system" mode (a launchd LaunchDaemon runs the agent as
/// root). User-facing equivalent of "Keep connected in the background".
///
/// Sequence (load-bearing — see Plan A3 + the C1 inline-attach fix):
///   1. Stop the bundled child via AppState::shutdown_agent(). This
///      releases UDP :4242 BEFORE the new system agent tries to bind.
///   2. Single osascript admin prompt that copies the binary into
///      /usr/local/bin/hop-agent and runs `hop-agent install
///      --migrate-from <user-config>`. The migrate step moves
///      enrollments + writes the mirror token file the .app will
///      read on its next refresh.
///   3. Invalidate the cached endpoint AND inline-probe for the
///      system agent's newly-written mirror token + port. Without
///      this step the .app's spawn_and_watch only ran ONCE at launch
///      and won't re-discover the system agent — the WebView would
///      show "agent unreachable" until the user manually relaunches.
///   4. Emit `agent-ready` so the JS layer's agent.refresh() fires.
///
/// On error (admin prompt cancelled, migration failed): no system
/// agent took over, so the bundled child is started again, and the
/// error is returned so the UI surfaces it.
#[tauri::command]
fn convert_to_system_service(app: AppHandle, state: State<'_, Arc<AppState>>) -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (app, state);
        return Err("convert_to_system_service: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        let home = std::env::var("HOME")
            .map_err(|_| "HOME env var not set".to_string())?;
        let user_config = std::path::PathBuf::from(home)
            .join("Library")
            .join("Application Support")
            .join("hopssh");
        // Built while the bundled child still runs: building it asks
        // both agents their version, and a slow answer must not leave
        // the app without an agent for longer.
        let script = convert_script(
            &agent,
            std::path::Path::new("/usr/local/bin/hop-agent"),
            &user_config,
        );

        // Step 1 — stop bundled BEFORE the admin prompt. Any other
        // ordering racey-fails at the kernel UDP-bind stage.
        state.shutdown_agent();

        // Step 2 — privileged migration. Single admin prompt.
        if let Err(e) = run_osascript(&script) {
            // Cancelled, or the install failed: no service took over.
            // Start the bundled agent again, or the device stays off
            // the network until the app is reopened. (spawn_and_watch
            // attaches to a service instead if one is installed.)
            state.endpoint.lock().take();
            if let Err(spawn) = agent::spawn_and_watch(&app, &state) {
                log::error!("could not start the bundled agent again: {spawn}");
            }
            return Err(e);
        }

        // Step 3 — invalidate cached endpoint, then inline-probe for
        // the new system agent. launchd takes ~200-500ms to spawn the
        // daemon + write the mirror-token + port file, so we retry
        // with backoff for up to 5s.
        state.endpoint.lock().take();
        let endpoint = wait_for_system_agent(std::time::Duration::from_secs(5))
            .ok_or_else(|| {
                "Migration succeeded but the system agent didn't come up within 5s. \
                 Try turning \"Keep connected in the background\" on again, or check \
                 Console.app for com.hopssh.agent errors."
                    .to_string()
            })?;
        log::info!("post-convert attached to system agent at {}", endpoint.host);
        *state.endpoint.lock() = Some(endpoint);

        // Step 4 — tell the JS layer the endpoint is fresh; it'll
        // re-fetch /local/status on the next refresh.
        let _ = app.emit("agent-ready", ());

        // Phase Y (F5, v0.10.90): the user just opted into "Run in
        // the background" — system mode means hopssh is meant to be
        // always-on. The natural mental-model extension: the tray
        // icon should appear on login too. Auto-enable autostart,
        // BUT only if the user hasn't already explicitly toggled it
        // (start_at_login_explicit=false). If they toggled it OFF
        // before, respect that choice — the user wins.
        let prefs = read_desktop_prefs();
        if !prefs.start_at_login_explicit && !prefs.start_at_login {
            let mut new_prefs = prefs;
            new_prefs.start_at_login = true;
            // start_at_login_explicit stays false here — this is an
            // auto-default, not a user-explicit choice. If the user
            // later flips the toggle in Settings, set_start_at_login
            // sets the explicit flag and locks in their preference.
            if let Err(e) = write_desktop_prefs(&new_prefs) {
                log::warn!("failed to persist auto-enabled start_at_login: {e}");
            } else if let Err(e) = sync_autostart_with_pref(&app, true) {
                log::warn!("failed to register LaunchAgent for auto-enabled start_at_login: {e}");
            } else {
                log::info!("autostart auto-enabled on first system-mode opt-in");
            }
        }

        Ok("hopssh now runs in the background".to_string())
    }
}

/// wait_for_system_agent retries try_attach_to_system_agent every 200ms
/// until it succeeds or the budget runs out. Used by the convert flow
/// to bridge the gap between launchctl bootstrap returning and launchd
/// actually spawning the daemon + the daemon writing its mirror files.
#[cfg(target_os = "macos")]
fn wait_for_system_agent(budget: std::time::Duration) -> Option<LocalAgentEndpoint> {
    use std::time::Instant;
    let deadline = Instant::now() + budget;
    while Instant::now() < deadline {
        if let Some(ep) = agent::try_attach_to_system_agent() {
            return Some(ep);
        }
        std::thread::sleep(std::time::Duration::from_millis(200));
    }
    // One last try after the deadline elapsed.
    agent::try_attach_to_system_agent()
}

/// Revert from "system" mode back to "bundled" mode. Mirror of
/// convert_to_system_service.
///
/// Sequence:
///   1. Single osascript admin prompt that runs `hop-agent uninstall`
///      (no --purge) to stop + unload the LaunchDaemon, then moves
///      /etc/hop-agent/* back into the user's configDir.
///   2. Invalidate cached endpoint, then inline-spawn a fresh bundled
///      child via agent::spawn_and_watch and emit agent-ready. Same
///      reasoning as convert_to_system_service: don't leave the .app
///      stranded waiting for an event that may never fire.
#[tauri::command]
fn revert_to_bundled(app: AppHandle, state: State<'_, Arc<AppState>>) -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        let _ = (app, state);
        return Err("revert_to_bundled: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        let home = std::env::var("HOME")
            .map_err(|_| "HOME env var not set".to_string())?;
        let user_config = std::path::PathBuf::from(home)
            .join("Library")
            .join("Application Support")
            .join("hopssh");

        // Resolve the console user from the calling Tauri process's
        // env. The Tauri shell runs AS the console user, so $USER is
        // exactly what we need to bake into the privileged osascript
        // (where $USER would be "root" and $SUDO_USER would be empty).
        let console_user = std::env::var("USER")
            .map_err(|_| "USER env var not set; cannot resolve console user for chown".to_string())?;
        if console_user == "root" || console_user.is_empty() {
            return Err(format!(
                "refusing to revert: $USER is {:?} (expected console user, not root)",
                console_user
            ));
        }

        let script = build_revert_script(&user_config, &console_user);
        run_osascript(&script)?;

        // Invalidate so the next attach probe sees no system agent.
        state.endpoint.lock().take();

        // Re-run spawn_and_watch — the system mirror files are now
        // gone (the script's `hop-agent uninstall` removed them via
        // the launchd uninstall path), so spawn_and_watch's probe
        // misses the system path and falls through to spawning a
        // fresh bundled child against the now-restored user
        // configDir.
        let state_clone = Arc::clone(&*state);
        if let Err(e) = agent::spawn_and_watch(&app, &state_clone) {
            return Err(format!("uninstalled system service but failed to restart bundled agent: {e}"));
        }

        Ok("hopssh now runs only while the .app is open".to_string())
    }
}

/// Remove /usr/local/bin/hop only if it's a symlink to our bundle —
/// won't touch any unrelated `hop` binary the user installed.
#[tauri::command]
fn uninstall_cli_symlink(_app: AppHandle) -> Result<String, String> {
    #[cfg(not(target_os = "macos"))]
    {
        return Err("uninstall_cli_symlink: only supported on macOS".to_string());
    }
    #[cfg(target_os = "macos")]
    {
        let agent = resolve_agent_path()
            .ok_or_else(|| "could not locate bundled hop-agent binary".to_string())?;
        let target = std::path::Path::new("/usr/local/bin/hop");
        if !target.exists() {
            return Ok("/usr/local/bin/hop not present; nothing to do".to_string());
        }
        match std::fs::read_link(target) {
            Ok(link) if link == agent => {
                let script = r#"do shell script "rm /usr/local/bin/hop" with administrator privileges"#;
                run_osascript(script).map(|_| "/usr/local/bin/hop removed".to_string())
            }
            Ok(link) => Err(format!(
                "/usr/local/bin/hop points at {} (not our bundle); refusing to remove",
                link.display()
            )),
            Err(_) => Err("/usr/local/bin/hop is not a symlink; refusing to remove".to_string()),
        }
    }
}

/// Run an osascript with the given AppleScript source. Returns stdout
/// on success, stderr-prefixed on failure. macOS-only; protected by
/// caller's #[cfg(target_os = "macos")] guard.
#[cfg(target_os = "macos")]
fn run_osascript(script: &str) -> Result<String, String> {
    let out = std::process::Command::new("/usr/bin/osascript")
        .arg("-e")
        .arg(script)
        .output()
        .map_err(|e| format!("osascript spawn failed: {e}"))?;
    if !out.status.success() {
        let stderr = String::from_utf8_lossy(&out.stderr).trim().to_string();
        // Cancel-on-prompt → exit code 1 with this stderr.
        if stderr.contains("User canceled") {
            return Err("admin prompt cancelled by user".to_string());
        }
        return Err(format!("osascript failed: {stderr}"));
    }
    Ok(String::from_utf8_lossy(&out.stdout).trim().to_string())
}

/// The tray menu: the status lines first (disabled: they say, they don't do),
/// then the actions. Built at launch with "Connecting…" and again by
/// set_tray_status_lines when a line changes.
fn build_tray_menu<R: tauri::Runtime, M: Manager<R>>(
    m: &M,
    lines: &[String],
) -> tauri::Result<Menu<R>> {
    let mut status = Vec::with_capacity(lines.len());
    for (i, line) in lines.iter().enumerate() {
        status.push(MenuItem::with_id(
            m,
            format!("status-{i}"),
            line,
            false,
            None::<&str>,
        )?);
    }
    let sep0 = PredefinedMenuItem::separator(m)?;
    let show = MenuItem::with_id(m, "show", "Show hopssh", true, None::<&str>)?;
    let add = MenuItem::with_id(m, "add", "Add a network…", true, None::<&str>)?;
    let sep1 = PredefinedMenuItem::separator(m)?;
    let check_update =
        MenuItem::with_id(m, "checkUpdate", "Check for updates…", true, None::<&str>)?;
    let sep2 = PredefinedMenuItem::separator(m)?;
    let about = MenuItem::with_id(m, "about", "About hopssh", true, None::<&str>)?;
    let quit = MenuItem::with_id(
        m,
        "quit",
        quit_label_for(std::env::consts::OS),
        true,
        None::<&str>,
    )?;
    let mut items: Vec<&dyn tauri::menu::IsMenuItem<R>> = Vec::new();
    for item in &status {
        items.push(item);
    }
    if !status.is_empty() {
        items.push(&sep0);
    }
    items.extend([
        &show as &dyn tauri::menu::IsMenuItem<R>,
        &add,
        &sep1,
        &check_update,
        &sep2,
        &about,
        &quit,
    ]);
    Menu::with_items(m, &items)
}

/// JS sends the tray menu's status lines with every status report (every
/// 5 s): trayMenuLines in device-status.ts. The menu is rebuilt only when a
/// line changed, since a rebuild can close a menu the user has open.
#[tauri::command]
fn set_tray_status_lines(
    app: AppHandle,
    state: State<'_, Arc<AppState>>,
    lines: Vec<String>,
) -> Result<(), String> {
    let mut last = state.tray_lines.lock();
    if *last == lines {
        return Ok(());
    }
    if let Some(tray) = app.tray_by_id("main") {
        let menu = build_tray_menu(&app, &lines).map_err(|e| e.to_string())?;
        tray.set_menu(Some(menu)).map_err(|e| e.to_string())?;
        *last = lines;
    }
    Ok(())
}

/// JS calls this when the aggregate connection state changes. Valid
/// values: "connected", "relay", "disconnected". Anything else falls
/// back to "disconnected" (safer than panicking on bad input).
#[tauri::command]
fn set_tray_state(app: AppHandle, state: String) -> Result<(), String> {
    let bytes: &[u8] = match state.as_str() {
        "connected" => include_bytes!("../icons/tray/tray-connected@2x.png"),
        "relay" => include_bytes!("../icons/tray/tray-relay@2x.png"),
        _ => include_bytes!("../icons/tray/tray-disconnected@2x.png"),
    };
    let img = tauri::image::Image::from_bytes(bytes).map_err(|e| e.to_string())?;
    if let Some(tray) = app.tray_by_id("main") {
        tray.set_icon(Some(img)).map_err(|e| e.to_string())?;
        // set_icon replaces the NSImage; the template flag lives on the
        // image, not on the tray, so it must be re-applied after every
        // swap. Without this the icon renders as opaque dark RGBA on a
        // dark menubar instead of macOS-auto-flipping with the bg.
        tray.set_icon_as_template(true).map_err(|e| e.to_string())?;
    }
    Ok(())
}

pub fn run() {
    env_logger::Builder::from_env(env_logger::Env::default().default_filter_or("info")).init();

    // macOS: a second copy ends here, before it starts anything. Not for
    // `tauri dev`, which may run beside the installed app.
    #[cfg(target_os = "macos")]
    if !tauri::is_dev() {
        let lock = desktop_prefs_path().map(|p| p.with_file_name("desktop.lock"));
        let login_start = std::env::args().any(|a| a == "--start-minimized");
        if !one_copy::may_run(lock, login_start) {
            return;
        }
    }

    let app_state = Arc::new(AppState::default());
    let state_for_setup = Arc::clone(&app_state);

    // SIGINT/SIGTERM handler: kill the child agent and exit cleanly. Without
    // this, kill <pid> on the parent leaves the agent running. Drop's not
    // invoked under signal-driven exit.
    let state_for_signal = Arc::clone(&app_state);
    if let Err(e) = ctrlc::set_handler(move || {
        log::info!("received termination signal, shutting down");
        state_for_signal.shutdown_agent();
        std::process::exit(0);
    }) {
        log::warn!("could not install signal handler: {e}");
    }

    let builder = tauri::Builder::default();
    // Windows and Linux: closing hides to the tray, so the process outlives its
    // window. A second launch shows that window instead of starting another
    // copy with its own agent on the same enrollments. macOS: see one_copy.
    #[cfg(not(target_os = "macos"))]
    let builder = builder.plugin(tauri_plugin_single_instance::init(|app, _, _| {
        show_main(app)
    }));
    builder
        .plugin(tauri_plugin_opener::init())
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_updater::Builder::new().build())
        // OS notifications: a network down for a minute, and back
        // (notificationsFor in device-status.ts).
        .plugin(tauri_plugin_notification::init())
        // Phase Y (v0.10.90): autostart on macOS login. The plugin
        // manages ~/Library/LaunchAgents/<bundle-id>.plist when the
        // user enables autostart via Settings → "Open hopssh on
        // login". The `--start-minimized` arg is passed to the .app
        // when launchd auto-launches it; we detect the arg in
        // setup() and hide the main window so the user only sees
        // the menubar icon, not a popped-up window. See F7 + F4 in
        // the Phase Y plan.
        .plugin(tauri_plugin_autostart::init(
            tauri_plugin_autostart::MacosLauncher::LaunchAgent,
            Some(vec!["--start-minimized"]),
        ))
        .manage(app_state)
        .invoke_handler(tauri::generate_handler![
            local_api_endpoint,
            retry_attach_system_agent,
            get_start_at_login,
            set_start_at_login,
            show_main_window,
            set_tray_tooltip,
            set_tray_state,
            set_tray_status_lines,
            install_status,
            install_system_service,
            uninstall_system_service,
            install_cli_symlink,
            uninstall_cli_symlink,
            reset_hopssh,
            uninstall_hopssh_full,
            quit_app,
            convert_to_system_service,
            revert_to_bundled,
            get_keep_in_dock,
            set_keep_in_dock,
            take_no_tray_notice,
            close_behaviour,
            check_remote_version,
            install_update,
            desktop_update_check,
            desktop_update_install,
            open_external_url,
            open_agent_logs,
            copy_diagnostic_info,
            open_terminal_webview
        ])
        .setup(move |app| {
            // Phase Y (F7, v0.10.90): if launchd auto-launched us with
            // `--start-minimized`, hide the main window so the user
            // only sees the menubar icon. The tauri-plugin-autostart
            // passes this arg when the LaunchAgent fires on login;
            // double-clicking the .app from /Applications never
            // includes the arg. Without this, the user gets a window
            // popping up unprompted on every login — wrong UX for an
            // always-on tray utility.
            //
            // tauri.conf.json's visible:true creates the window; we
            // hide it here BEFORE the WebView paints anything visible.
            let started_minimized = std::env::args().any(|a| a == "--start-minimized");
            // A login launch starts hidden only where something brings the
            // window back: the Dock on macOS, the tray on Windows and Linux.
            // A Linux desktop with no tray host shows the window instead,
            // or nothing would be visible at all.
            let start_hidden = started_minimized && start_hidden_here();
            // A background service left dead by the update that started
            // this app is repaired here, off the main thread.
            #[cfg(target_os = "macos")]
            std::thread::spawn(repair_background_service);
            // macOS: the Dock entry follows the window (see dock_regular),
            // so a login launch that starts hidden starts without a Dock
            // icon, unless the user keeps hopssh in the Dock. Set before
            // the hide below so the icon does not flash.
            sync_dock_policy(app.handle(), !start_hidden, None);
            if start_hidden {
                if let Some(w) = app.get_webview_window("main") {
                    let _ = w.hide();
                }
                log::info!("autostart launch detected (--start-minimized); window hidden, tray only");
            }

            // Phase Y (F4, v0.10.90): self-heal autostart state.
            // The persisted pref is the user's intent; the LaunchAgent
            // file on disk is the actual state. They should match —
            // sync_autostart_with_pref reconciles them. This handles
            // cases where the user manually deleted the LaunchAgent
            // via System Settings, or the .app upgraded across the
            // boundary that introduced this plugin (Phase Y itself).
            let prefs = read_desktop_prefs();
            if let Err(e) = sync_autostart_with_pref(&app.handle(), prefs.start_at_login) {
                // Non-fatal — log and continue. The user can fix from
                // Settings → "Open hopssh on login".
                log::warn!("autostart sync at startup failed: {e}");
            }

            // Build menubar tray menu. Its status line says "Connecting…"
            // until the window sends the first report.
            let menu = build_tray_menu(app.handle(), &["Connecting…".to_string()])?;

            // Use the four-dots template icon at boot, NOT
            // app.default_window_icon() — that's the colorful 128px
            // app icon and lights up with a background blob in the
            // menubar. The template variant is monochrome + alpha so
            // macOS auto-flips it for dark/light menubar without a
            // background. State updates after the agent connects swap
            // to connected/relay variants via set_tray_state.
            let boot_icon_bytes: &[u8] = include_bytes!("../icons/tray/tray-disconnected@2x.png");
            let boot_icon = tauri::image::Image::from_bytes(boot_icon_bytes)
                .expect("tray-disconnected@2x.png must be valid PNG");
            // macOS and Linux: a click on the tray icon (left or right)
            // opens the menu; the tray never shows the window directly.
            // The window appears (a) on app launch via tauri.conf.json's
            // "visible": true, (b) via the "Show hopssh" menu item, or
            // (c) on RunEvent::Reopen when the user clicks the Dock
            // icon while the app is already running with the window
            // hidden (see app.run handler below). Linux trays send no
            // clicks to the app at all, so there the menu is the only way.
            let builder = TrayIconBuilder::with_id("main")
                .icon(boot_icon)
                .icon_as_template(true)
                .menu(&menu);
            // show_menu_on_left_click(true) tells muda/NSStatusItem to
            // pop the menu on every primary-button click, same as right
            // click. No click handler here: on macOS it would race with
            // the menu.
            #[cfg(not(target_os = "windows"))]
            let builder = builder.show_menu_on_left_click(true);
            // Windows: a left click opens the window and a right click the
            // menu, as Windows apps do.
            #[cfg(target_os = "windows")]
            let builder =
                builder
                    .show_menu_on_left_click(false)
                    .on_tray_icon_event(|tray, event| {
                        if let tauri::tray::TrayIconEvent::Click {
                            button: tauri::tray::MouseButton::Left,
                            button_state: tauri::tray::MouseButtonState::Up,
                            ..
                        } = event
                        {
                            show_main(tray.app_handle());
                        }
                    });
            let _tray = builder
                .on_menu_event(|app, event| {
                    // Every path back to the window goes through show_main,
                    // which restores the Dock entry on macOS first. About
                    // also asks the UI to open the About panel.
                    match event.id.as_ref() {
                        "show" => show_main(app),
                        "about" => {
                            show_main(app);
                            let _ = app.emit("tray-action", "about");
                        }
                        "add" => {
                            show_main(app);
                            let _ = app.emit("tray-action", "add");
                        }
                        "checkUpdate" => {
                            show_main(app);
                            let _ = app.emit("tray-action", "checkUpdate");
                        }
                        "quit" => app.exit(0),
                        _ => {}
                    }
                })
                .build(app)?;

            // Spawn the agent and parse its stdout.
            let app_handle = app.handle().clone();
            let state_for_agent = Arc::clone(&state_for_setup);
            std::thread::spawn(move || {
                if let Err(e) = agent::spawn_and_watch(&app_handle, &state_for_agent) {
                    log::error!("agent spawn watcher exited with error: {e}");
                }
            });

            // Phase Q: watch system-local-api-{port,token} for
            // external daemon respawns (launchctl kickstart, system
            // boot, crash recovery). On mirror-file change, re-probe
            // + replace endpoint + emit agent-ready so the JS layer
            // resets its cached endpoint via the existing Phase D
            // infrastructure.
            agent::watch_system_mirror(app.handle().clone(), Arc::clone(&state_for_setup));

            Ok(())
        })
        .on_window_event(|window, event| {
            // On macOS the window-close button hides the main window instead
            // of exiting, matching menubar-app conventions. Use Cmd-Q (or the
            // tray's Quit menu item) for a real exit. A terminal window is
            // not the menu bar window: closing it closes it.
            #[cfg(target_os = "macos")]
            {
                match event {
                    tauri::WindowEvent::CloseRequested { api, .. } if window.label() == "main" => {
                        api.prevent_close();
                        let _ = window.hide();
                        sync_dock_policy(window.app_handle(), false, None);
                    }
                    tauri::WindowEvent::Destroyed if window.label() != "main" => {
                        let app = window.app_handle();
                        sync_dock_policy(app, main_window_visible(app), Some(window.label()));
                    }
                    _ => {}
                }
            }
            // Windows and Linux: closing the main window hides it to the
            // tray. A Linux desktop with no tray host has no way back, so
            // there closing quits, and the next launch says why once. A tray
            // that could not be checked keeps the window open. The other
            // windows (terminals) close normally.
            #[cfg(not(target_os = "macos"))]
            {
                if let tauri::WindowEvent::CloseRequested { api, .. } = event {
                    if window.label() == "main" {
                        let action = close_action_here();
                        api.prevent_close();
                        match action {
                            CloseAction::Hide => {
                                let _ = window.hide();
                            }
                            CloseAction::Keep => {
                                log::warn!("could not check the tray; the window stays open");
                            }
                            CloseAction::Quit => {
                                quit_without_tray();
                                window.app_handle().exit(0);
                            }
                        }
                    }
                }
            }
        })
        .build(tauri::generate_context!())
        .expect("error while building tauri application")
        .run(move |app_handle, event| match event {
            tauri::RunEvent::Exit => {
                if let Some(state) = app_handle.try_state::<Arc<AppState>>() {
                    state.shutdown_agent();
                }
            }
            tauri::RunEvent::ExitRequested { .. } => {
                #[cfg(target_os = "macos")]
                one_copy::release();
                if let Some(state) = app_handle.try_state::<Arc<AppState>>() {
                    state.shutdown_agent();
                }
            }
            // macOS-only: fires when the user clicks the .app icon in
            // the Dock or double-clicks /Applications/hopssh.app while
            // the app is already running. Without this handler, the
            // click is a no-op when the window is hidden — making the
            // .app feel "broken" to anyone who closes the window via
            // the red dot (which hides on macOS, see on_window_event
            // above).
            #[cfg(target_os = "macos")]
            tauri::RunEvent::Reopen { .. } => {
                // show_main restores the Dock entry before it shows the
                // window, so a Dock click brings both back together.
                show_main(app_handle);
            }
            _ => {}
        });
}

/// Resolve the path to the bundled hop-agent binary.
///
/// Resolution order:
///   1. `HOPSSH_AGENT_BINARY` env var (highest priority, for dev override).
///   2. `<bundle>/Contents/Resources/hop-agent` — production macOS bundle.
///   3. `/usr/lib/hopssh/binaries/hop-agent` — production Linux .deb / .rpm.
///      Tauri 2 sticks bundle.resources at /usr/lib/<productName>/<resource-path>
///      when packaging .deb / .rpm; the desktop binary itself lands at
///      /usr/bin/hopssh-desktop.
///   4. `<install-dir>\hop-agent.exe` — production Windows NSIS / MSI.
///      Tauri puts bundle.resources right next to the .exe on Windows.
///   5. Sibling of the exe — for some dev/test layouts (cross-platform).
///   6. Walk up from the exe and look in `src-tauri/binaries/hop-agent[.exe]` —
///      `cargo tauri dev` resolves the exe to target/debug/<bin>, so this
///      finds the dev-built sidecar without env config.
pub fn resolve_agent_path() -> Option<PathBuf> {
    if let Ok(p) = std::env::var("HOPSSH_AGENT_BINARY") {
        let p = PathBuf::from(p);
        if p.exists() {
            return Some(p);
        }
    }

    // EXE_SUFFIX is "" on Unix, ".exe" on Windows. Append to the file
    // name when probing — Linux/macOS look for "hop-agent", Windows
    // for "hop-agent.exe".
    let agent_basename = format!("hop-agent{}", std::env::consts::EXE_SUFFIX);

    if let Ok(exe) = std::env::current_exe() {
        if let Some(parent) = exe.parent() {
            let candidates = [
                // macOS .app: <bundle>/Contents/MacOS/<bin>
                //             + Contents/Resources/(binaries/)hop-agent.
                // Tauri preserves the relative path of bundle resources,
                // so bundle.resources = "binaries/hop-agent*" lands at
                // Resources/binaries/hop-agent on a real install.
                parent.join("../Resources/binaries").join(&agent_basename),
                parent.join("../Resources").join(&agent_basename),
                // Windows NSIS / MSI: hopssh-desktop.exe + hop-agent.exe
                // sit in the same install dir (per-user NSIS lands in
                // %LOCALAPPDATA%\hopssh\, MSI in Program Files\hopssh\).
                // Tauri ships bundle.resources alongside the binary on
                // Windows — no Resources/ subdir.
                parent.join(&agent_basename),
                // Linux .deb / .rpm: /usr/bin/hopssh-desktop +
                // /usr/lib/hopssh/binaries/hop-agent. Tauri picks the
                // /usr/lib/<productName>/ tree for resources on Debian
                // and RPM packages. The relative climb from /usr/bin
                // is ../lib/hopssh/binaries/.
                parent.join("../lib/hopssh/binaries").join(&agent_basename),
                parent.join("../lib/hopssh").join(&agent_basename),
            ];
            for c in candidates {
                if c.exists() {
                    return Some(c);
                }
            }
        }
        // Walk up to find src-tauri/binaries/hop-agent[.exe] — used by
        // cargo tauri dev when the binary lives at the project root.
        let mut p = exe.clone();
        for _ in 0..7 {
            if !p.pop() {
                break;
            }
            let candidate = p.join("src-tauri/binaries").join(&agent_basename);
            if candidate.exists() {
                return Some(candidate);
            }
            let candidate2 = p.join(&agent_basename);
            if candidate2.exists() {
                return Some(candidate2);
            }
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::Path;

    /// Tripwire: the Reset path MUST keep the binary AND pass --yes.
    /// Without --yes the agent waits for stdin which the
    /// osascript-spawned shell can't supply, hanging the UI.
    #[test]
    fn reset_command_keeps_binary_and_skips_prompt() {
        let path = Path::new("/usr/local/bin/hop-agent");
        let s = build_uninstall_script(path, false);
        assert!(s.contains("--purge"), "Reset must include --purge: {s}");
        assert!(
            s.contains("--remove-binary=false"),
            "Reset MUST keep the binary (--remove-binary=false): {s}"
        );
        assert!(
            !s.contains("--remove-binary "),
            "Reset must NOT use bare --remove-binary (which would delete it): {s}"
        );
        assert!(
            s.contains("--yes"),
            "Reset must pass --yes (osascript shell has no stdin): {s}"
        );
        assert!(
            !s.contains("--remove-logs"),
            "Reset must NOT remove logs (forensic value preserved): {s}"
        );
    }

    /// Tripwire: the Uninstall path MUST remove the binary AND pass --yes.
    #[test]
    fn uninstall_full_command_removes_binary_and_skips_prompt() {
        let path = Path::new("/usr/local/bin/hop-agent");
        let s = build_uninstall_script(path, true);
        assert!(s.contains("--purge"), "Uninstall must include --purge: {s}");
        assert!(
            s.contains("--remove-binary "),
            "Uninstall must include bare --remove-binary (the variant that removes): {s}"
        );
        assert!(
            !s.contains("--remove-binary=false"),
            "Uninstall must NOT use --remove-binary=false: {s}"
        );
        assert!(
            s.contains("--yes"),
            "Uninstall must pass --yes (osascript shell has no stdin): {s}"
        );
    }

    /// Tripwire: the AppleScript wrapping uses single-quoted POSIX paths
    /// to survive paths with spaces, and runs with administrator
    /// privileges so the agent can remove root-owned files like the
    /// LaunchDaemon plist.
    #[test]
    fn uninstall_command_runs_privileged() {
        let path = Path::new("/Applications/hopssh.app/Contents/Resources/binaries/hop-agent");
        let s = build_uninstall_script(path, true);
        assert!(
            s.contains("with administrator privileges"),
            "must request admin to remove root-owned files: {s}"
        );
        assert!(s.contains("'/Applications/hopssh.app/"));
    }

    /// Tripwire: the convert-to-system script must include both the
    /// binary copy AND the `--migrate-from` invocation in a SINGLE
    /// shell so the user sees ONE admin prompt. Splitting them across
    /// two osascript calls would prompt twice — usability regression.
    #[test]
    fn convert_command_single_admin_prompt() {
        let agent = Path::new("/Applications/hopssh.app/Contents/Resources/binaries/hop-agent");
        let user_config = Path::new("/Users/alice/Library/Application Support/hopssh");
        let s = build_convert_script(agent, user_config, true);
        assert!(s.contains("cp '"), "must copy the bundled binary: {s}");
        assert!(s.contains("/usr/local/bin/hop-agent"), "must target /usr/local/bin: {s}");
        assert!(s.contains("install --migrate-from"), "must invoke migrate-from: {s}");
        // The copy must be followed by an ad-hoc re-sign, before the
        // service is installed: `cp` drops the signature validity and
        // launchd's AMFI kills the spawned agent at every start (exit
        // 69, OS_REASON_CODESIGNING) — the 2026-12-10 MBP incident.
        let cp_at = s.find("cp '").expect("copy step");
        let sign_at = s
            .find("codesign --force --sign - /usr/local/bin/hop-agent.new")
            .unwrap_or_else(|| panic!("the copy must be re-signed ad-hoc: {s}"));
        let rename_at = s
            .find("mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent")
            .unwrap_or_else(|| panic!("the copy must be renamed into place: {s}"));
        let install_at = s.find("install --migrate-from").expect("install step");
        assert!(
            cp_at < sign_at && sign_at < rename_at && rename_at < install_at,
            "copy, re-sign, rename, then install: {s}"
        );
        assert!(
            !s.contains("binaries/hop-agent' /usr/local/bin/hop-agent &&"),
            "never copy over the installed agent: {s}"
        );
        assert!(s.contains("'/Users/alice/"), "must quote the user config path: {s}");
        assert!(
            s.contains("with administrator privileges"),
            "must request admin in a single prompt: {s}"
        );
        // The two steps should be chained with `&&`, not separate
        // osascript calls. A second `do shell script` would mean two
        // admin prompts.
        assert_eq!(
            s.matches("do shell script").count(),
            1,
            "convert script must use exactly one privileged shell: {s}"
        );
    }

    /// A stand-in hop-agent: a script that prints what `hop-agent
    /// version` prints.
    #[cfg(unix)]
    fn fake_agent(dir: &Path, name: &str, version: &str) -> std::path::PathBuf {
        use std::os::unix::fs::PermissionsExt;
        let path = dir.join(name);
        std::fs::write(
            &path,
            format!("#!/bin/sh\necho 'hop-agent {version} (abc1234)'\n"),
        )
        .expect("write fake agent");
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755))
            .expect("chmod fake agent");
        path
    }

    /// "Keep connected in the background" must never take the service back a
    /// release. `hop-agent update` can put /usr/local/bin/hop-agent
    /// ahead of the app, and while a release's macOS build is uploading
    /// (or after it failed) the DMG is the release before. Same rule as
    /// install-mac.sh: vX.Y.Z compared by number; anything else is not
    /// compared, and the app's agent goes in.
    #[cfg(unix)]
    #[test]
    fn convert_never_takes_the_service_agent_back() {
        let user_config = Path::new("/Users/alice/Library/Application Support/hopssh");
        // (name, app's agent, service's agent or None for no file, copied)
        let rows: &[(&str, &str, Option<&str>, bool)] = &[
            ("app older", "v0.11.34", Some("v0.11.35"), false),
            ("older by number", "v0.11.9", Some("v0.11.10"), false),
            ("older by major", "v0.99.99", Some("v1.0.0"), false),
            ("same release", "v0.11.35", Some("v0.11.35"), true),
            ("app newer", "v0.11.35", Some("v0.11.34"), true),
            ("newer by number", "v0.11.10", Some("v0.11.9"), true),
            ("service is a dev build", "v0.11.35", Some("dev"), true),
            ("dev build of a tag", "v0.11.35", Some("v0.11.36-2-g"), true),
            ("service: 4 numbers", "v0.11.35", Some("v0.11.36.1"), true),
            ("app is not a release", "dev", Some("v0.11.35"), true),
            ("app after a tag", "v0.11.35-dirty", Some("v0.11.36"), true),
            ("app has two numbers", "v0.11", Some("v0.12.0"), true),
            ("no service agent", "v0.11.35", None, true),
        ];
        let mut wrong = Vec::new();
        for (name, app, service, copied) in rows {
            let dir = tempdir_lite();
            let agent = fake_agent(&dir, "bundled-hop-agent", app);
            let service_agent = match service {
                Some(v) => fake_agent(&dir, "service-hop-agent", v),
                None => dir.join("service-hop-agent"),
            };
            let s = convert_script(&agent, &service_agent, user_config);
            if s.contains("cp '") != *copied {
                wrong.push(format!(
                    "{name}: app {app}, service {service:?}: copied should be {copied}: {s}"
                ));
            }
            // Whatever the copy decision, a copy is always re-signed:
            // `cp` drops the signature validity and launchd's AMFI kills
            // the spawned agent at every start (exit 69) — the 2026-12-10
            // MBP incident.
            if *copied && !s.contains("mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent") {
                wrong.push(format!("{name}: the copy must be signed and renamed into place: {s}"));
            }
            if !s.contains("/usr/local/bin/hop-agent install --migrate-from '/Users/alice/") {
                wrong.push(format!("{name}: the service must still be installed: {s}"));
            }
            if s.matches("do shell script").count() != 1 {
                wrong.push(format!("{name}: must be one admin prompt: {s}"));
            }
            let _ = std::fs::remove_dir_all(&dir);
        }
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// Tripwire on the order in convert_to_system_service: the script
    /// is built (asking both agents their version, the service's at
    /// /usr/local/bin/hop-agent) while the bundled child still runs;
    /// the child is stopped before the admin prompt, or the new
    /// service can't bind UDP :4242.
    #[test]
    fn convert_command_stops_bundled_first_then_admin_prompt() {
        let src = std::fs::read_to_string(file!()).expect("read lib.rs");
        let body = convert_body(&src);
        let at = |needle: &str| {
            body.find(needle)
                .unwrap_or_else(|| panic!("convert_to_system_service must contain {needle:?}"))
        };
        let build = at("convert_script(");
        let stop = at("state.shutdown_agent()");
        let prompt = at("run_osascript(&script)");
        assert!(
            build < stop,
            "build the script (version check) before stopping the bundled agent"
        );
        assert!(
            stop < prompt,
            "stop the bundled agent before the admin prompt"
        );
        let call = &body[build..build + body[build..].find(");").expect("end of the call")];
        assert!(
            call.contains("\"/usr/local/bin/hop-agent\""),
            "the service's agent is /usr/local/bin/hop-agent: {call}"
        );
    }

    /// The source of convert_to_system_service, up to the next function.
    fn convert_body(src: &str) -> &str {
        let start = src
            .find("fn convert_to_system_service(")
            .expect("convert_to_system_service must exist");
        let after = &src[start..];
        let end = after
            .find("\n/// wait_for_system_agent")
            .expect("wait_for_system_agent's doc comment follows convert_to_system_service");
        &after[..end]
    }

    /// Tripwire: the bundled agent is stopped for the admin prompt.
    /// When the prompt is cancelled, or the install fails, no service
    /// took over: the bundled agent must be started again, or the
    /// device stays off the network until the app is reopened. (After
    /// a successful install the service holds the ports, so the later
    /// "didn't come up" error must not start it.)
    #[test]
    fn convert_starts_the_bundled_agent_again_when_the_prompt_fails() {
        let src = std::fs::read_to_string(file!()).expect("read lib.rs");
        let body = convert_body(&src);
        let stop = body
            .find("state.shutdown_agent()")
            .expect("convert_to_system_service stops the bundled agent");
        let wait = body
            .find("wait_for_system_agent(")
            .expect("convert_to_system_service waits for the service");
        let after_stop = &body[stop..wait];
        assert!(
            !after_stop.contains("?;"),
            "no early return between stopping the bundled agent and the service: {after_stop}"
        );
        let prompt = after_stop
            .find("run_osascript(&script)")
            .expect("the admin prompt follows the stop");
        let on_error = &after_stop[prompt..];
        let respawn = on_error.find("agent::spawn_and_watch(");
        let give_up = on_error.find("return Err(");
        assert!(
            matches!((respawn, give_up), (Some(r), Some(g)) if r < g),
            "on an error from the admin prompt, start the bundled agent, then return the error: {on_error}"
        );
        assert!(
            !body[wait..].contains("spawn_and_watch("),
            "after a successful install the service holds the ports: no bundled agent"
        );
    }

    /// The version check runs on the main thread before the admin
    /// prompt: an agent that doesn't answer must not freeze the app.
    #[cfg(unix)]
    #[test]
    fn agent_version_gives_up_on_an_agent_that_hangs() {
        use std::os::unix::fs::PermissionsExt;
        let dir = tempdir_lite();
        let path = dir.join("hanging-hop-agent");
        std::fs::write(&path, "#!/bin/sh\nexec sleep 30\n").expect("write hanging agent");
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755)).expect("chmod");
        let start = std::time::Instant::now();
        let v = agent_version(&path, std::time::Duration::from_millis(300));
        let took = start.elapsed();
        let _ = std::fs::remove_dir_all(&dir);
        assert_eq!(v, None);
        assert!(took < std::time::Duration::from_secs(5), "took {took:?}");
    }

    /// Tripwire: the revert-to-bundled script must (a) `hop-agent
    /// uninstall` to stop the LaunchDaemon AND (b) move the configs
    /// back to the user's dir, in a single admin prompt.
    #[test]
    fn revert_command_uninstall_then_migrate_back() {
        let user_config = Path::new("/Users/alice/Library/Application Support/hopssh");
        let s = build_revert_script(user_config, "alice");
        assert!(s.contains("uninstall"), "must run hop-agent uninstall: {s}");
        assert!(s.contains("/etc/hop-agent"), "must reference system configDir: {s}");
        assert!(s.contains("'/Users/alice/"), "must reference user config dest: {s}");
        assert!(
            s.contains("with administrator privileges"),
            "must request admin: {s}"
        );
        assert_eq!(
            s.matches("do shell script").count(),
            1,
            "revert script must use exactly one privileged shell: {s}"
        );
    }

    /// Tripwire (locked in after the v0.10.56 broken-revert incident):
    /// the username for chown MUST be baked into the script string at
    /// command-build time. We CANNOT defer to a runtime $SUDO_USER or
    /// $USER inside `osascript ... with administrator privileges`:
    /// Apple's SecurityAuthorization-driven privileged execution does
    /// NOT set $SUDO_USER (only sudo does), and $USER inside the root
    /// shell is "root". Both would chown to wrong user, leaving the
    /// migrated configs unreadable to the bundled hop-agent child.
    ///
    /// This is a BEHAVIOR test: it asserts the LITERAL username is in
    /// the script and the unexpanded-shell-var forms are NOT. The
    /// previous v0.10.56 test was a source-scan that asserted the
    /// presence of the (broken) "$SUDO_USER" string — passed but the
    /// runtime chown was a silent no-op.
    #[test]
    fn revert_command_bakes_console_user_at_build_time() {
        let user_config = Path::new("/Users/alice/Library/Application Support/hopssh");
        let s = build_revert_script(user_config, "alice");
        assert!(
            s.contains("'alice':staff"),
            "username must be baked in literally: {s}"
        );
        assert!(
            !s.contains("$SUDO_USER"),
            "must NOT defer to runtime $SUDO_USER (osascript admin doesn't set it): {s}"
        );
        assert!(
            !s.contains("$USER"),
            "must NOT defer to runtime $USER (= 'root' inside admin shell): {s}"
        );
        assert!(s.contains("chown"), "must chown the migrated configs: {s}");
    }

    /// Tripwire: revert must also remove the stale mirror token + port
    /// files. Otherwise the next launch's try_attach_to_system_agent
    /// probe reads them, attempts a TCP-connect to the dead system
    /// agent's port, and falls through anyway — but the visible
    /// effect is a brief "Connecting..." stutter on every relaunch.
    /// Cleaning them at revert time keeps the user's home dir tidy.
    #[test]
    fn revert_command_removes_stale_mirror_files() {
        let user_config = Path::new("/Users/alice/Library/Application Support/hopssh");
        let s = build_revert_script(user_config, "alice");
        assert!(
            s.contains("system-local-api-token"),
            "must rm the stale mirror token: {s}"
        );
        assert!(
            s.contains("system-local-api-port"),
            "must rm the stale mirror port file: {s}"
        );
    }

    /// Tripwire (locked in after dark-menubar tray icon rendered opaque
    /// dark instead of auto-flipping white): set_tray_state MUST call
    /// set_icon_as_template(true) after every set_icon() swap. The
    /// template flag lives on the NSImage, not on the tray; replacing
    /// the image drops the flag.
    #[test]
    fn set_tray_state_reapplies_template_after_set_icon() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let cmd = src
            .split("fn set_tray_state(")
            .nth(1)
            .expect("set_tray_state command must exist");
        let body = cmd
            .split("\n}\n")
            .next()
            .expect("set_tray_state body must end with closing brace");
        assert!(
            body.contains("set_icon(Some(img))"),
            "set_tray_state must call set_icon — body: {body}"
        );
        assert!(
            body.contains("set_icon_as_template(true)"),
            "set_tray_state MUST call set_icon_as_template(true) after \
             set_icon — without it macOS renders the new NSImage as \
             plain RGBA, not template-flipped. Body: {body}"
        );
    }

    /// Tripwire: what a click on the tray icon does on each OS. macOS and
    /// Linux: any click opens the menu, never the window (a menu bar app;
    /// Linux trays send no clicks anyway). Windows: a left click opens the
    /// window and a right click the menu, as Windows apps do. The click
    /// handler is compiled for Windows only: on macOS it would race with the
    /// menu. Source-scan because a real Tauri runtime is out of reach for
    /// unit tests.
    #[test]
    fn tray_left_click_opens_menu() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Find the TrayIconBuilder::with_id("main") block.
        let block = src
            .split("TrayIconBuilder::with_id(\"main\")")
            .nth(1)
            .expect("tray builder must exist");
        // Truncate at the .build(app)?; site that ends the chain.
        let block = block
            .split(".build(app)?")
            .next()
            .expect("tray builder must call .build(app)");
        let others_at = block
            .find("#[cfg(not(target_os = \"windows\"))]")
            .expect("the tray must have a branch for macOS and Linux");
        let windows_at = block
            .find("#[cfg(target_os = \"windows\")]")
            .expect("the tray must have a Windows-only branch for the left click");
        let built_at = block
            .find("let _tray")
            .expect("the tray must be built after the per-OS branches");
        assert!(
            others_at < windows_at && windows_at < built_at,
            "tray ORDER: the macOS/Linux branch, then the Windows branch, then the build. Block: {block}"
        );
        let others = &block[others_at..windows_at];
        let windows = &block[windows_at..built_at];
        assert!(
            others.contains("show_menu_on_left_click(true)"),
            "macOS and Linux: a left click must open the menu, not the window. Branch: {others}"
        );
        assert!(
            windows.contains("show_menu_on_left_click(false)"),
            "Windows: a left click must not open the menu. Branch: {windows}"
        );
        for needed in [
            "on_tray_icon_event",
            "MouseButton::Left",
            "MouseButtonState::Up",
            "show_main(",
        ] {
            assert!(
                windows.contains(needed),
                "Windows: a left click must open the window through show_main; `{needed}` is missing. Branch: {windows}"
            );
        }
        assert_eq!(
            block.matches("on_tray_icon_event").count(),
            1,
            "the click handler must exist only in the Windows branch: on macOS it races with the menu. Block: {block}"
        );
    }

    /// Phase AA (v0.10.92) — Tripwire: uninstall_hopssh_full MUST
    /// call `app.autolaunch().disable()` BEFORE invoking the
    /// privileged uninstall script. Pre-fix the desktop's autostart
    /// LaunchAgent (~/Library/LaunchAgents/com.hopssh.desktop.plist)
    /// would survive uninstall_hopssh_full, leaving a dangling plist
    /// pointing at the deleted .app. Disabling first is more correct
    /// than relying on the agent uninstall to rm the file: the
    /// plugin's API both deletes AND unloads from launchd in one op.
    #[test]
    fn uninstall_full_disables_autostart_first() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let fn_marker = "fn uninstall_hopssh_full(";
        let start = src
            .find(fn_marker)
            .expect("uninstall_hopssh_full must exist");
        let after = &src[start..];
        // Take everything up through the next top-level `#[tauri::command]`.
        let body_end = after.find("\n#[tauri::command]").unwrap_or(after.len());
        let body = &after[..body_end];

        let disable_idx = body.find("autolaunch().disable()").or_else(|| body.find("autolaunch()"));
        let osascript_idx = body.find("run_osascript(");

        let disable_idx = disable_idx.expect(
            "uninstall_hopssh_full must call app.autolaunch().disable() — without it, \
             ~/Library/LaunchAgents/com.hopssh.desktop.plist survives uninstall and \
             leaves a dangling LaunchAgent on the user's Mac"
        );
        let osascript_idx = osascript_idx.expect("uninstall_hopssh_full must call run_osascript");
        assert!(
            disable_idx < osascript_idx,
            "ORDERING REGRESSION: autolaunch().disable() (offset {disable_idx}) must come \
             BEFORE run_osascript (offset {osascript_idx}) — disable() is what cleanly \
             unloads from launchd, the privileged uninstall script just rm's the file"
        );
    }

    /// Phase Y (v0.10.90) — Tripwire: Cargo.toml MUST list
    /// tauri-plugin-autostart. Without it, the .app has no
    /// mechanism to autostart on macOS login and we regress to the
    /// pre-Phase-Y bug where the agent runs but the GUI doesn't.
    #[test]
    fn cargo_toml_includes_tauri_plugin_autostart() {
        let toml_path = Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
        let toml = std::fs::read_to_string(&toml_path)
            .expect("Cargo.toml must be readable");
        assert!(
            toml.contains("tauri-plugin-autostart"),
            "Cargo.toml must depend on tauri-plugin-autostart for Phase Y autostart"
        );
    }

    /// Windows and Linux: closing hides to the tray, so the process outlives its
    /// window. A second launch must show that window, not start a second agent
    /// on the same enrollments. The plugin is target-specific: macOS has its
    /// own check (one_copy).
    #[test]
    fn second_launch_shows_the_running_window_off_macos() {
        let toml_path = Path::new(env!("CARGO_MANIFEST_DIR")).join("Cargo.toml");
        let toml = std::fs::read_to_string(&toml_path).expect("Cargo.toml must be readable");
        let table = toml
            .split("[target.'cfg(not(target_os = \"macos\"))'.dependencies]")
            .nth(1)
            .expect("Cargo.toml needs a non-macOS dependency table for the single-instance plugin");
        let table = table.split("\n[").next().unwrap_or(table);
        assert!(
            table.contains("tauri-plugin-single-instance"),
            "the non-macOS table must hold tauri-plugin-single-instance"
        );

        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Only run() itself: this test's own source sits later in the file and
        // would otherwise match the strings it searches for.
        let start = src.find("pub fn run() {").expect("run() must exist");
        let run_fn = &src[start..];
        let run_fn = &run_fn[..run_fn.find("\n}\n").expect("run() must end")];
        let body: String = run_fn.chars().filter(|c| !c.is_whitespace()).collect();
        let init = body
            .find("tauri_plugin_single_instance::init(|app,_,_|{show_main(app)})")
            .expect("run() must register the single-instance plugin, and its callback must show the main window");
        let first_plugin = body
            .find(".plugin(tauri_plugin_opener::init())")
            .expect("run() must register the opener plugin");
        assert!(
            init < first_plugin,
            "the single-instance plugin must be registered before the other plugins"
        );
    }

    /// macOS: a second copy ends before run() starts anything, and the lock is
    /// gone before an update opens the new app.
    #[test]
    fn second_copy_ends_first_on_macos() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src.find("pub fn run() {").expect("run() must exist");
        let run_fn = &src[start..];
        let run_fn = &run_fn[..run_fn.find("\n}\n").expect("run() must end")];
        let check = run_fn
            .find("if !one_copy::may_run(lock, login_start) {\n            return;")
            .expect("run() must end when another copy runs");
        let state = run_fn.find("AppState::default()").expect("run() must make the state");
        assert!(check < state, "the check must come before everything else in run()");
        let exit = run_fn
            .find("RunEvent::ExitRequested")
            .expect("run() must handle ExitRequested");
        let exit = &run_fn[exit..];
        let release = exit.find("one_copy::release()").expect("ExitRequested must release the lock");
        let stop = exit.find("shutdown_agent()").expect("ExitRequested must stop the agent");
        assert!(release < stop, "stopping the agent takes time; the lock must be gone first");
    }

    /// Phase Y — Tripwire: get_start_at_login + set_start_at_login
    /// Tauri commands MUST be registered in invoke_handler. Otherwise
    /// the JS Settings panel gets "command not found" and the toggle
    /// silently fails.
    #[test]
    fn start_at_login_commands_in_invoke_handler() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Locate the invoke_handler array.
        let start = src
            .find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler must exist");
        let end = src[start..]
            .find("])")
            .expect("invoke_handler must terminate with `])`");
        let handler_block = &src[start..start + end];
        assert!(
            handler_block.contains("get_start_at_login"),
            "get_start_at_login must be registered in invoke_handler. Block: {handler_block}"
        );
        assert!(
            handler_block.contains("set_start_at_login"),
            "set_start_at_login must be registered in invoke_handler. Block: {handler_block}"
        );
    }

    /// Phase Y — Tripwire: setup() MUST call sync_autostart_with_pref
    /// at startup. This is the self-healing layer — if the pref says
    /// ON but the LaunchAgent file is missing (or vice versa), we
    /// reconcile. Without this, drift between pref and disk is silent.
    #[test]
    fn setup_syncs_autostart_with_pref() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let setup_marker = ".setup(move |app|";
        let start = src
            .find(setup_marker)
            .expect("setup() block must exist");
        // Take ~6000 chars after the marker to cover the full setup body.
        let end = (start + 6000).min(src.len());
        let setup_body = &src[start..end];
        assert!(
            setup_body.contains("sync_autostart_with_pref"),
            "setup() must call sync_autostart_with_pref so the LaunchAgent state matches the persisted pref at every launch"
        );
    }

    /// Phase Y — Tripwire: setup() MUST detect the --start-minimized
    /// arg and hide the main window when present. This is the
    /// autostart-launch UX: tray icon visible, window hidden until
    /// user clicks. Without this the user sees a window pop up on
    /// every login — wrong UX for an always-on tray utility.
    #[test]
    fn setup_handles_start_minimized_arg() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let setup_marker = ".setup(move |app|";
        let start = src
            .find(setup_marker)
            .expect("setup() block must exist");
        let end = (start + 6000).min(src.len());
        let setup_body = &src[start..end];
        assert!(
            setup_body.contains("--start-minimized"),
            "setup() must detect the --start-minimized arg passed by tauri-plugin-autostart on login launches"
        );
        // The arg-detection MUST run BEFORE any window.show() in
        // setup() — otherwise the window flashes visible for one
        // frame before being hidden.
        let minimized_idx = setup_body
            .find("--start-minimized")
            .expect("anchor must exist");
        if let Some(show_idx) = setup_body.find(".show()") {
            assert!(
                minimized_idx < show_idx,
                "ORDERING REGRESSION: --start-minimized detection (offset {minimized_idx}) must come BEFORE any window.show() (offset {show_idx}) in setup() — otherwise the window flashes visible on autostart launches"
            );
        }
    }

    /// Phase Y — Tripwire: convert_to_system_service auto-enables
    /// autostart on first opt-in. The user's mental model is
    /// "always-on hopssh = tray on login too" — this auto-default
    /// matches that. The auto-enable respects start_at_login_explicit
    /// so it only fires when the user hasn't already touched the toggle.
    #[test]
    fn convert_auto_enables_autostart_on_first_opt_in() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let fn_marker = "fn convert_to_system_service(";
        let start = src
            .find(fn_marker)
            .expect("convert_to_system_service must exist");
        // Find the next standalone "fn " or "/// " block start that
        // marks the end of this function.
        let after = &src[start..];
        let body_end = after
            .find("\n/// wait_for_system_agent")
            .or_else(|| after.find("\n/// Revert from"))
            .unwrap_or(after.len());
        let body = &after[..body_end];

        assert!(
            body.contains("start_at_login_explicit"),
            "convert_to_system_service must check start_at_login_explicit so it only auto-enables when the user hasn't already touched the toggle"
        );
        assert!(
            body.contains("sync_autostart_with_pref"),
            "convert_to_system_service must call sync_autostart_with_pref to register the LaunchAgent on first opt-in"
        );
    }

    /// Phase Y — Behavioral: writing start_at_login=true to the prefs
    /// file and reading it back round-trips. Belt-and-braces against
    /// a future refactor that breaks the serde derive on DesktopPrefs.
    #[test]
    fn start_at_login_pref_round_trip() {
        // A tempdir path, not the real prefs location, and no environment
        // changes: the tests run in parallel and share the environment.
        let tmp = tempdir_lite();
        let path = tmp.join("desktop-prefs.json");

        let prefs = DesktopPrefs {
            keep_in_dock: true,
            start_at_login: true,
            start_at_login_explicit: true,
            ..Default::default()
        };
        write_desktop_prefs_at(&path, &prefs).expect("write_desktop_prefs_at must succeed");
        let loaded = read_desktop_prefs_at(&path);
        assert_eq!(loaded.start_at_login, true);
        assert_eq!(loaded.start_at_login_explicit, true);
        assert_eq!(loaded.keep_in_dock, true);

        // Cleanup.
        let _ = std::fs::remove_dir_all(&tmp);
    }

    /// Prefs live where each OS keeps user settings: under ~/Library on macOS,
    /// $XDG_CONFIG_HOME (or ~/.config) on Linux, and %APPDATA% on Windows. A
    /// relative XDG_CONFIG_HOME is ignored, as the XDG spec requires.
    #[test]
    fn desktop_prefs_path_follows_each_os() {
        let base = std::env::temp_dir();
        let home = base.join("h");
        let xdg = base.join("x");
        let appdata = base.join("a");
        let file = "desktop-prefs.json";
        assert_eq!(
            desktop_prefs_path_in("macos", Some(&home), None, None),
            Some(home.join("Library/Application Support/hopssh").join(file))
        );
        assert_eq!(
            desktop_prefs_path_in("linux", Some(&home), Some(&xdg), None),
            Some(xdg.join("hopssh").join(file))
        );
        assert_eq!(
            desktop_prefs_path_in("linux", Some(&home), None, None),
            Some(home.join(".config/hopssh").join(file))
        );
        assert_eq!(
            desktop_prefs_path_in("linux", Some(&home), Some(Path::new("relative")), None),
            Some(home.join(".config/hopssh").join(file)),
            "a relative XDG_CONFIG_HOME is ignored"
        );
        assert_eq!(
            desktop_prefs_path_in("windows", None, None, Some(&appdata)),
            Some(appdata.join("hopssh").join(file))
        );
        assert_eq!(
            desktop_prefs_path_in("windows", Some(&home), None, None),
            None,
            "Windows has no prefs path without APPDATA; HOME does not stand in for it"
        );
        assert_eq!(desktop_prefs_path_in("macos", None, None, None), None);
    }

    /// Older builds kept the prefs file under the home folder on every OS. Its
    /// copy is made once, when the per-OS file is absent. The old file stays,
    /// and a later launch never overwrites the new one.
    #[test]
    fn legacy_prefs_are_copied_once() {
        let tmp = tempdir_lite();
        let legacy = tmp.join("old").join("desktop-prefs.json");
        let new = tmp.join("new").join("hopssh").join("desktop-prefs.json");
        std::fs::create_dir_all(legacy.parent().expect("legacy has a parent"))
            .expect("create legacy dir");
        std::fs::write(&legacy, r#"{"keep_in_dock": true}"#).expect("write legacy prefs");

        migrate_legacy_prefs(&new, &legacy);
        assert!(
            read_desktop_prefs_at(&new).keep_in_dock,
            "the first launch copies the old prefs to the per-OS location"
        );

        std::fs::write(&legacy, r#"{"keep_in_dock": false}"#).expect("rewrite legacy prefs");
        migrate_legacy_prefs(&new, &legacy);
        assert!(
            read_desktop_prefs_at(&new).keep_in_dock,
            "a later launch does not copy again over the per-OS file"
        );
        assert!(legacy.exists(), "the old file is left where it was");
        let _ = std::fs::remove_dir_all(&tmp);
    }

    /// The prefs reader copies the old file before it reads, so a user who
    /// upgrades keeps their settings on the first launch.
    #[test]
    fn read_desktop_prefs_migrates_before_reading() {
        let src = std::fs::read_to_string(file!()).expect("lib.rs must be readable");
        let idx = src
            .find("fn read_desktop_prefs() -> DesktopPrefs {")
            .expect("read_desktop_prefs must exist");
        let body = &src[idx..];
        let body = &body[..body
            .find("\n}\n")
            .expect("read_desktop_prefs body must end")];
        let migrate = body
            .find("migrate_legacy_prefs(")
            .expect("read_desktop_prefs must copy the legacy prefs file");
        let read = body
            .find("read_desktop_prefs_at(")
            .expect("read_desktop_prefs must read through read_desktop_prefs_at");
        assert!(
            migrate < read,
            "MIGRATION ORDER: the legacy copy (offset {migrate}) must run before the read (offset {read})"
        );
    }

    /// Dock: the Dock entry (and Cmd-Tab) follows the window. It shows while
    /// the main window or a terminal window is shown, and goes away with
    /// them, unless the user keeps hopssh in the Dock.
    #[test]
    fn dock_follows_the_window_unless_kept() {
        // Default (not kept): Regular only while a window is shown.
        assert!(dock_regular(false, true, false), "main window shown");
        assert!(dock_regular(false, false, true), "terminal window shown");
        assert!(
            !dock_regular(false, false, false),
            "every window hidden: menu bar only"
        );
        // Kept: Regular even with every window hidden.
        assert!(dock_regular(true, false, false), "kept in the Dock");
        assert!(dock_regular(true, true, true));
    }

    /// Dock: a file written before the rename carries `hide_from_dock`. The
    /// Dock is off by default now, and that is what each old value maps to
    /// (true meant "menu bar only", false cannot be told from "never set"),
    /// so the old key is ignored and no value is carried over.
    #[test]
    fn legacy_hide_from_dock_pref_maps_to_the_menu_bar_default() {
        for legacy in [
            r#"{"hide_from_dock": true, "start_at_login": true}"#,
            r#"{"hide_from_dock": false, "start_at_login": true}"#,
            r#"{"start_at_login": true}"#,
        ] {
            let p: DesktopPrefs =
                serde_json::from_str(legacy).expect("a pre-rename prefs file must still parse");
            assert!(!p.keep_in_dock, "{legacy} must give the menu bar default");
            assert!(p.start_at_login, "{legacy} must keep the other prefs");
        }
    }

    /// Dock: every path back to the main window goes through show_main,
    /// which restores the Dock entry before it shows the window (the OS
    /// honors the policy when the app activates). Source-scan, because the
    /// Tauri runtime is out of reach for unit tests.
    #[test]
    fn show_main_restores_the_dock_entry_before_showing() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find("fn show_main(")
            .expect("show_main helper must exist");
        let body = &src[start..];
        let body = &body[..body.find("\n}\n").expect("show_main body must end")];
        let regular = body
            .find("ActivationPolicy::Regular")
            .expect("show_main must restore ActivationPolicy::Regular");
        let show = body
            .find(".show()")
            .expect("show_main must show the window");
        assert!(
            regular < show,
            "show_main ORDERING: the policy must be Regular (offset {regular}) before .show() (offset {show}), or the Dock entry stays away"
        );
    }

    /// The Dock follows the windows, so every event that opens or closes one
    /// must re-decide it: hiding the main window, a terminal window going
    /// away (Destroyed, with the closing window ignored), and opening a
    /// terminal window. A plant that drops any one leaves the Dock entry
    /// where the last window left it.
    #[test]
    fn window_events_resync_the_dock() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".on_window_event(|window, event| {")
            .expect("on_window_event handler must exist");
        let body = &src[start..];
        let body = &body[..body
            .find(".build(tauri::generate_context!())")
            .expect("on_window_event must precede build")];
        let close = body
            .find("WindowEvent::CloseRequested")
            .expect("main close must be handled");
        let destroyed = body
            .find("WindowEvent::Destroyed")
            .expect("a closed terminal window must be handled");
        let close_arm = &body[close..destroyed];
        let hide = close_arm
            .find("window.hide()")
            .expect("main close must hide the window");
        let resync = close_arm
            .find("sync_dock_policy(")
            .expect("main close must re-decide the Dock");
        assert!(
            hide < resync,
            "main close: the window must be hidden (offset {hide}) before the Dock is re-decided (offset {resync}), or the count includes the window being hidden"
        );
        let destroyed_arm = &body[destroyed..];
        let destroyed_arm = &destroyed_arm[..destroyed_arm
            .find("_ => {}")
            .expect("the window-event match must end with a default arm")];
        assert!(
            destroyed_arm.contains("sync_dock_policy(")
                && destroyed_arm.contains("Some(window.label())"),
            "a closed terminal window must re-decide the Dock with that window ignored, or it keeps the Dock entry. Arm: {destroyed_arm}"
        );
        let term = src
            .find("async fn open_terminal_webview(")
            .expect("open_terminal_webview must exist");
        let term = &src[term..];
        let term = &term[..term
            .find("\n}\n")
            .expect("open_terminal_webview body must end")];
        assert!(
            term.contains("sync_dock_policy("),
            "opening a terminal window must re-decide the Dock, or it stays hidden while the window is up"
        );
    }

    /// Linux: closing hides to the tray only when the session bus shows a tray
    /// host. No host quits, since there would be no way back to the window. A
    /// tray that could not be asked keeps the window open: a guess either way
    /// could drop the connection or strand the window.
    #[test]
    fn close_follows_the_tray_answer_on_linux() {
        assert_eq!(
            close_action_on("linux", TrayHost::Present),
            CloseAction::Hide,
            "Linux with a tray host hides to it"
        );
        assert_eq!(
            close_action_on("linux", TrayHost::Absent),
            CloseAction::Quit,
            "Linux with no tray host quits on close"
        );
        assert_eq!(
            close_action_on("linux", TrayHost::Unknown),
            CloseAction::Keep,
            "a tray that could not be checked (no dbus-send, no session bus) must not quit"
        );
    }

    /// Windows always has a notification area, and macOS hides through its own
    /// close path: neither quits on close, whatever the Linux probe would say.
    #[test]
    fn close_on_windows_and_macos_hides_whatever_the_tray_answer() {
        for tray in [TrayHost::Present, TrayHost::Absent, TrayHost::Unknown] {
            assert_eq!(close_action_on("windows", tray), CloseAction::Hide);
            assert_eq!(close_action_on("macos", tray), CloseAction::Hide);
        }
    }

    /// A login launch may keep the window hidden only when something brings
    /// it back: the Dock on macOS, the tray elsewhere. Otherwise nothing is
    /// visible at all.
    #[test]
    fn start_hidden_needs_a_way_back() {
        assert!(
            may_start_hidden_on("macos", TrayHost::Unknown),
            "macOS: the Dock and the menu bar bring it back"
        );
        assert!(may_start_hidden_on("windows", TrayHost::Unknown));
        assert!(may_start_hidden_on("linux", TrayHost::Present));
        assert!(
            !may_start_hidden_on("linux", TrayHost::Absent),
            "no tray: the window must show"
        );
        assert!(
            !may_start_hidden_on("linux", TrayHost::Unknown),
            "a tray that could not be checked: the window must show"
        );
    }

    /// The tray check asks the session bus. Only a literal `true` or `false`
    /// is an answer; an error or empty output is not asked.
    #[test]
    fn status_notifier_answer_is_read_strictly() {
        assert_eq!(status_notifier_answer("true\n"), Some(true));
        assert_eq!(status_notifier_answer("false\n"), Some(false));
        assert_eq!(status_notifier_answer(""), None);
        assert_eq!(
            status_notifier_answer("Error org.freedesktop.DBus.Error.ServiceUnknown"),
            None
        );
    }

    /// One yes from either watcher name means a tray. A clean no from every name
    /// means none. Anything else (dbus-send missing, no session bus, a name not
    /// asked) cannot tell a missing tray from a broken check, so it is Unknown.
    #[test]
    fn tray_host_needs_a_yes_or_a_clean_no() {
        assert_eq!(tray_host_from(&[Some(true), None]), TrayHost::Present);
        assert_eq!(tray_host_from(&[None, Some(true)]), TrayHost::Present);
        assert_eq!(
            tray_host_from(&[Some(false), Some(false)]),
            TrayHost::Absent,
            "both names asked and neither has an owner"
        );
        assert_eq!(
            tray_host_from(&[None, None]),
            TrayHost::Unknown,
            "nothing could be asked (no dbus-send, no session bus): not a no"
        );
        assert_eq!(
            tray_host_from(&[Some(false), None]),
            TrayHost::Unknown,
            "one name could not be asked: not a clean no"
        );
        assert_eq!(tray_host_from(&[]), TrayHost::Unknown);
    }

    /// Settings words the close behaviour: hide, quit, or keep (unknown).
    #[test]
    fn close_behaviour_names_what_the_window_does() {
        assert_eq!(close_behaviour_word(CloseAction::Hide), "tray");
        assert_eq!(close_behaviour_word(CloseAction::Quit), "quit");
        assert_eq!(close_behaviour_word(CloseAction::Keep), "unknown");
    }

    /// The bus probe runs inside the close handler, so a stuck bus must not
    /// hang the close: a command past its limit is killed, no answer.
    #[cfg(unix)]
    #[test]
    fn run_with_timeout_gives_up_on_a_stuck_command() {
        let started = std::time::Instant::now();
        let out = run_with_timeout(
            std::process::Command::new("sleep").arg("10"),
            std::time::Duration::from_millis(100),
        );
        assert!(out.is_none(), "a command past its limit gives no answer");
        assert!(
            started.elapsed() < std::time::Duration::from_secs(5),
            "the limit must bound the wait, took {:?}",
            started.elapsed()
        );
    }

    #[cfg(unix)]
    #[test]
    fn run_with_timeout_returns_output_in_time() {
        let out = run_with_timeout(
            std::process::Command::new("echo").arg("true"),
            std::time::Duration::from_secs(5),
        );
        assert_eq!(out.as_deref().map(str::trim), Some("true"));
    }

    /// A desktop with no tray quits on close and says why, once. The notice
    /// is persisted: the next launch shows it, and later quits stay quiet.
    #[test]
    fn no_tray_notice_shows_once() {
        let mut prefs = DesktopPrefs::default();
        assert!(
            !take_pending_no_tray_notice(&mut prefs),
            "nothing pending on a fresh install"
        );
        mark_no_tray_notice(&mut prefs);
        assert!(
            take_pending_no_tray_notice(&mut prefs),
            "the next launch shows the notice"
        );
        assert!(
            !take_pending_no_tray_notice(&mut prefs),
            "the notice is shown once"
        );
        mark_no_tray_notice(&mut prefs);
        assert!(
            !take_pending_no_tray_notice(&mut prefs),
            "once said, a later quit does not repeat it"
        );
    }

    /// Closing the main window on Windows or Linux: decide first, always keep
    /// the native close from going through, then (only with no tray) record the
    /// notice and quit. An unknown tray keeps the window open and never quits.
    #[test]
    fn close_without_tray_quits_and_records_the_notice() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".on_window_event(|window, event| {")
            .expect("on_window_event handler must exist");
        let body = &src[start..];
        let body = &body[..body
            .find(".build(tauri::generate_context!())")
            .expect("on_window_event must precede build")];
        let branch = body
            .find("if let tauri::WindowEvent::CloseRequested { api, .. } = event")
            .expect("the Windows and Linux close branch must exist");
        let branch = &body[branch..];
        let decide = branch
            .find("close_action_here()")
            .expect("close must ask what the window's close does here");
        let keep = branch
            .find("api.prevent_close()")
            .expect("close must stop the native close before acting");
        let record = branch
            .find("quit_without_tray()")
            .expect("close without a tray must record the notice");
        let exit = branch
            .find("exit(0)")
            .expect("close without a tray must quit");
        assert!(
            decide < keep && keep < record && record < exit,
            "close ORDERING: decide (offset {decide}), prevent the native close (offset {keep}), record the notice (offset {record}), then quit (offset {exit})"
        );
        let unknown = branch
            .find("CloseAction::Keep")
            .expect("an unknown tray must have its own arm");
        let quit_arm = branch
            .find("CloseAction::Quit")
            .expect("the quit arm must exist");
        assert!(
            unknown < quit_arm,
            "the Keep arm must come before the Quit arm so its text can be read apart"
        );
        assert!(
            !branch[unknown..quit_arm].contains("exit("),
            "an unknown tray must never quit: the Keep arm contains an exit()"
        );
    }

    /// A login launch hides the window only when a tray or the Dock can bring
    /// it back. A Linux desktop with no tray host must show the window.
    #[test]
    fn setup_hides_only_with_a_way_back() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".setup(move |app|")
            .expect("setup() block must exist");
        let body = &src[start..(start + 4000).min(src.len())];
        assert!(
            body.contains("started_minimized && start_hidden_here()"),
            "setup() must hide at a login launch only when start_hidden_here() says a tray or the Dock brings the window back"
        );
    }

    /// A login launch that starts hidden must not show a Dock icon on macOS.
    /// setup() sets the activation policy from the launch before it hides the
    /// window, so the icon never appears. Removing that sync, or moving it after
    /// the hide, must fail here.
    #[test]
    fn setup_syncs_the_dock_before_a_login_launch_hides() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".setup(move |app|")
            .expect("setup() block must exist");
        let rest = &src[start..];
        let body = &rest[..rest
            .find(".on_window_event(")
            .expect("setup() must precede on_window_event")];
        let sync = body
            .find("sync_dock_policy(app.handle(), !start_hidden")
            .expect("setup() must sync the Dock with the launch: without it a login launch shows a Dock icon while its window is hidden");
        let hide = body
            .find("if start_hidden {")
            .expect("setup() must hide the window at a login launch");
        assert!(
            sync < hide,
            "setup ORDERING: sync the Dock (offset {sync}) before hiding the window (offset {hide}), or the icon flashes"
        );
    }

    /// The Linux tray probe runs from close and Settings. Both commands the
    /// frontend uses must be in the invoke handler.
    #[test]
    fn no_tray_commands_are_registered() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let handler = src
            .split("generate_handler![")
            .nth(1)
            .expect("invoke_handler must exist");
        let handler = handler.split(']').next().unwrap_or(handler);
        for cmd in ["take_no_tray_notice", "close_behaviour"] {
            assert!(handler.contains(cmd), "{cmd} must be in invoke_handler");
        }
    }

    /// Frontend wiring: the update install button belongs to the updater's
    /// banner (id -1) only, so the new reserved notice banner cannot pick it up.
    #[test]
    fn banner_install_button_is_the_updaters_only() {
        let manifest = Path::new(env!("CARGO_MANIFEST_DIR"));
        let strip = std::fs::read_to_string(
            manifest
                .join("..")
                .join("src")
                .join("lib")
                .join("BannerStrip.svelte"),
        )
        .expect("BannerStrip.svelte must be readable");
        assert!(
            strip.contains("b.id === -1 && pendingUpdateVersion()"),
            "the Install button must check the updater's id exactly (-1), not any negative id"
        );
        assert!(
            !strip.contains("b.id < 0"),
            "b.id < 0 would give the updater's Install button to every reserved-id banner"
        );
    }

    /// Frontend wiring: the launch notice is read from the agent-side prefs
    /// through take_no_tray_notice, and Settings states what closing does.
    #[test]
    fn frontend_shows_the_no_tray_notice_and_close_behaviour() {
        let manifest = Path::new(env!("CARGO_MANIFEST_DIR"));
        let app = std::fs::read_to_string(manifest.join("..").join("src").join("App.svelte"))
            .expect("App.svelte must be readable");
        assert!(
            app.contains("invoke<boolean>('take_no_tray_notice')"),
            "App.svelte must call take_no_tray_notice on launch and show the notice once"
        );
        let settings = std::fs::read_to_string(
            manifest
                .join("..")
                .join("src")
                .join("lib")
                .join("Settings.svelte"),
        )
        .expect("Settings.svelte must be readable");
        assert!(
            settings.contains("invoke<string>('close_behaviour')")
                && settings.contains("void loadClosesToTray();"),
            "Settings must ask close_behaviour when it opens, or the close note is never shown"
        );
    }

    /// The tray's quit item is "Exit" on Windows and "Quit" elsewhere, the
    /// wording each platform's users expect for the same action.
    #[test]
    fn tray_quit_label_follows_the_os() {
        assert_eq!(quit_label_for("windows"), "Exit hopssh");
        assert_eq!(quit_label_for("macos"), "Quit hopssh");
        assert_eq!(quit_label_for("linux"), "Quit hopssh");
    }

    /// "Show hopssh" and "About hopssh" bring the window back, so both must go
    /// through show_main (which restores the Dock entry on macOS). "About"
    /// also opens the About panel. A raw window show would skip the Dock.
    #[test]
    fn tray_show_and_about_restore_the_dock() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".on_menu_event(|app, event| {")
            .expect("tray on_menu_event handler must exist");
        let body = &src[start..];
        let body = &body[..body
            .find(".build(app)")
            .expect("tray on_menu_event must precede build")];
        assert!(
            body.contains("\"show\" => show_main(app)"),
            "tray Show must go through show_main, or the Dock entry stays away on macOS"
        );
        let about = body
            .find("\"about\" => {")
            .expect("tray About must have its own arm");
        let about = &body[about..];
        let about = &about[..about
            .find("\"add\" =>")
            .expect("About arm must precede the add arm")];
        assert!(
            about.contains("show_main(app)") && about.contains("emit(\"tray-action\", \"about\")"),
            "tray About must show the window through show_main and tell the UI to open About. Arm: {about}"
        );
        assert!(
            !body.contains(".show()"),
            "the tray must not call a raw window show: it skips the Dock entry on macOS"
        );
    }

    /// Closing a terminal window closes it. Only the main window is held back
    /// (it hides to the tray). Every CloseRequested arm must test the label.
    #[test]
    fn terminal_close_is_not_intercepted() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find(".on_window_event(|window, event| {")
            .expect("on_window_event handler must exist");
        let body = &src[start..];
        let body = &body[..body
            .find(".build(tauri::generate_context!())")
            .expect("on_window_event must precede build")];
        let mut found = 0;
        for (i, _) in body.match_indices("CloseRequested") {
            found += 1;
            let arm = &body[i..(i + 120).min(body.len())];
            assert!(
                arm.contains("label() == \"main\""),
                "a CloseRequested handler must be limited to the main window, or closing a terminal window is held back. Arm: {arm}"
            );
        }
        assert!(
            found >= 2,
            "both the macOS and the Windows/Linux close handlers must be present, found {found}"
        );
    }

    /// One name for background mode ("Keep connected in the background") in
    /// every place that shows it, and no window, Settings row or prompt says
    /// "Run in the background" any more, and the per-OS names for the login setting: macOS "Open
    /// at Login", Windows "Open hopssh on sign-in". The tray place is the menu
    /// bar (macOS), the notification area (Windows), or the tray (Linux).
    #[test]
    fn copy_names_follow_each_os() {
        let manifest = Path::new(env!("CARGO_MANIFEST_DIR"));
        let read = |name: &str| {
            std::fs::read_to_string(manifest.join("..").join("src").join("lib").join(name))
                .unwrap_or_else(|_| panic!("{name} must be readable"))
        };
        let settings = read("Settings.svelte");
        for needle in [
            "'Open at Login'",
            "'Open hopssh on sign-in'",
            "'notification area'",
            "Keep connected in the background</dt>",
        ] {
            assert!(
                settings.contains(needle),
                "Settings.svelte must carry the per-OS copy or name {needle}"
            );
        }
        assert!(
            read("SystemModeCTA.svelte").contains("Keep connected in the background"),
            "SystemModeCTA must use the one name for background mode"
        );
        assert!(
            read("Onboarding.svelte").contains("Keep connected in the background?"),
            "Onboarding's background prompt must use the one name for background mode"
        );
        let lib = manifest.join("..").join("src").join("lib");
        for entry in std::fs::read_dir(&lib).expect("src/lib must be readable") {
            let path = entry.expect("src/lib entry").path();
            if path.extension().and_then(|e| e.to_str()) != Some("svelte") {
                continue;
            }
            let text = std::fs::read_to_string(&path).expect("svelte file must be readable");
            assert!(
                !text.contains("Run in the background"),
                "{} still says \"Run in the background\"; the name is \"Keep connected in the background\"",
                path.display()
            );
        }
    }

    /// The tray's About item opens Settings with the About panel expanded.
    #[test]
    fn tray_about_opens_the_about_panel() {
        let manifest = Path::new(env!("CARGO_MANIFEST_DIR"));
        let app = std::fs::read_to_string(manifest.join("..").join("src").join("App.svelte"))
            .expect("App.svelte must be readable");
        assert!(
            app.contains("e.payload === 'about'"),
            "App.svelte must handle the tray's about action"
        );
        assert!(
            app.contains("openAbout={pendingAbout}"),
            "App.svelte must pass the About request to Settings"
        );
        let settings = std::fs::read_to_string(
            manifest
                .join("..")
                .join("src")
                .join("lib")
                .join("Settings.svelte"),
        )
        .expect("Settings.svelte must be readable");
        assert!(
            settings.contains("bind:open={aboutOpen}"),
            "the About <details> must be bound, so the tray can expand it"
        );
    }

    /// Helper: create a unique tempdir-style path. Avoids pulling in
    /// the `tempfile` crate just for one test.
    fn tempdir_lite() -> std::path::PathBuf {
        // Tests run on parallel threads, and the clock alone can give
        // two of them the same name: a counter keeps each one apart.
        static NEXT: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
        let n = NEXT.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let pid = std::process::id();
        let nanos = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.subsec_nanos())
            .unwrap_or(0);
        let dir = std::env::temp_dir().join(format!("hopssh-phasey-test-{pid}-{nanos}-{n}"));
        std::fs::create_dir_all(&dir).expect("tempdir must be creatable");
        dir
    }

    /// v0.10.89 (Phase X) — behavioral test for endpoint_alive.
    /// Bind a local TCP listener, probe → ok. Close listener, probe →
    /// false. Loopback connect-refused returns instantly (no flakes).
    #[test]
    fn endpoint_alive_handles_dead_port() {
        use crate::LocalAgentEndpoint;
        use std::net::TcpListener;

        let ln = TcpListener::bind("127.0.0.1:0").expect("bind loopback");
        let host = ln.local_addr().expect("local_addr").to_string();
        let ep = LocalAgentEndpoint {
            host: host.clone(),
            token: "test-token".into(),
        };
        assert!(
            crate::agent::endpoint_alive(&ep),
            "endpoint_alive must return true for a bound port (host={host})"
        );

        // Close the listener; the port becomes unbound (kernel rejects
        // SYN with RST → connect_refused, returned instantly).
        drop(ln);

        // Tiny grace for the kernel to fully release the bind. macOS
        // is fast here; 50ms is plenty.
        std::thread::sleep(std::time::Duration::from_millis(50));
        assert!(
            !crate::agent::endpoint_alive(&ep),
            "endpoint_alive must return false after the listener is dropped (host={host})"
        );
    }

    /// v0.10.89 (Phase X) — endpoint_alive must reject malformed host
    /// strings without panicking. Defense against future regressions
    /// where state.endpoint.host gets a non-SocketAddr value.
    #[test]
    fn endpoint_alive_rejects_malformed_host() {
        use crate::LocalAgentEndpoint;
        let ep = LocalAgentEndpoint {
            host: "not-a-socket-addr".into(),
            token: "test".into(),
        };
        assert!(
            !crate::agent::endpoint_alive(&ep),
            "endpoint_alive must return false for unparseable host"
        );
    }

    /// v0.10.89 (Phase X) — Tripwire: retry_attach_system_agent MUST
    /// use endpoint_alive (not bare is_some) when deciding whether to
    /// re-probe. Without this, the Retry button no-ops against a
    /// stale endpoint pointing at a dead daemon port — the exact
    /// regression Phase X exists to prevent.
    #[test]
    fn retry_attach_system_agent_uses_endpoint_alive() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let fn_marker = "fn retry_attach_system_agent(";
        let start = src
            .find(fn_marker)
            .expect("retry_attach_system_agent must exist");
        // Body ends at the next `#[tauri::command]` or `#[cfg(target_os` block,
        // whichever comes first. Approximate by scanning for the next "\n#["
        // marker.
        let after = &src[start..];
        let body_end = after.find("\n#[").unwrap_or(after.len());
        let body = &after[..body_end];

        assert!(
            body.contains("endpoint_alive"),
            "retry_attach_system_agent must call endpoint_alive — \
             bare is_some leaves the .app stuck against a dead-port endpoint. \
             Body: {body}"
        );
        // The clear-before-reattach invariant: state.endpoint.lock() = None
        // must run between the stale check and try_attach_to_system_agent.
        let stale_idx = body.find("endpoint_alive").unwrap();
        let clear_idx = body
            .find("state.endpoint.lock() = None")
            .expect("retry_attach_system_agent must clear state.endpoint before re-attach");
        let attach_idx = body
            .find("try_attach_to_system_agent(")
            .expect("retry_attach_system_agent must call try_attach_to_system_agent");
        assert!(
            stale_idx < clear_idx && clear_idx < attach_idx,
            "ORDERING REGRESSION: expected endpoint_alive (offset {stale_idx}) → \
             clear (offset {clear_idx}) → try_attach (offset {attach_idx}). \
             Re-ordering breaks the Phase X invariant."
        );
    }

    /// v0.10.89 (Phase X) — Tripwire: watch_system_mirror's periodic
    /// re-probe uses endpoint_alive, not bare is_some. Same rationale
    /// as retry_attach_system_agent's tripwire.
    #[test]
    fn watch_system_mirror_periodic_reprobe_uses_endpoint_alive() {
        let src = std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR")).join("src/agent.rs"),
        )
        .expect("must be able to read agent.rs");
        // Locate the periodic re-probe block. Anchor on the unique
        // comment phrase we wrote at the top of that block (NOT the
        // generic "Phase X)" marker, which also appears in
        // endpoint_alive's docstring elsewhere in the file).
        let anchor = "Phase X): predicate flipped";
        let start = src
            .find(anchor)
            .expect("Phase X periodic-reprobe anchor must exist in agent.rs");
        // Take a window of ~1500 chars after the anchor — covers the loop body.
        let end = (start + 1500).min(src.len());
        let block = &src[start..end];

        assert!(
            block.contains("endpoint_alive"),
            "periodic re-probe must call endpoint_alive — bare is_some leaves \
             the .app stuck against a dead-port endpoint"
        );
        assert!(
            block.contains("state.endpoint.lock() = None"),
            "periodic re-probe must clear stale state.endpoint before re-attach"
        );
    }

    /// Tripwire: try_attach_to_system_agent MUST retry the TCP-connect
    /// probe multiple times, not commit to a single 500ms shot. v0.10.87
    /// fixes the chronic "hopssh isn't running" false-positive caused by
    /// launch-time races between the .app and the system daemon. A
    /// regression to single-shot probing immediately re-introduces the
    /// stuck-state-after-restart bug.
    #[test]
    fn try_attach_to_system_agent_retries_probe() {
        let src = std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR")).join("src/agent.rs"),
        )
        .expect("must be able to read agent.rs");
        let fn_marker = "pub(crate) fn try_attach_to_system_agent()";
        let start = src
            .find(fn_marker)
            .expect("try_attach_to_system_agent must exist");
        let body_end = src[start..].find("\npub").unwrap_or(src.len() - start);
        let body = &src[start..start + body_end];
        assert!(
            body.contains("for attempt in 0..10"),
            "try_attach_to_system_agent must retry the TCP-connect probe \
             (look for `for attempt in 0..10`). Single-shot regressed → \
             chronic 'hopssh isn't running' false-positive returns."
        );
        assert!(
            body.contains("connect_timeout"),
            "try_attach_to_system_agent must use connect_timeout"
        );
    }

    /// Tripwire: spawn_and_watch MUST commit to system mode when mirror
    /// files exist, NOT fall through to bundled spawn. Falling through
    /// when the daemon is just slow at launch produces a permanently
    /// stuck .app — the bundled child can't bind ports the daemon
    /// already holds, state.endpoint stays None, UI shows "isn't
    /// running" until quit + relaunch.
    #[test]
    fn spawn_and_watch_commits_to_system_mode_when_mirror_exists() {
        let src = std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR")).join("src/agent.rs"),
        )
        .expect("must be able to read agent.rs");
        let fn_marker = "pub fn spawn_and_watch(";
        let start = src.find(fn_marker).expect("spawn_and_watch must exist");
        // Body ends at the next "pub fn" or "fn watch_stdout" marker.
        let body_end = src[start..]
            .find("\nfn watch_stdout")
            .or_else(|| src[start..].find("\npub fn watch_system_mirror"))
            .unwrap_or(src.len() - start);
        let body = &src[start..start + body_end];

        assert!(
            body.contains("system_mirror_files_exist()"),
            "spawn_and_watch must check system_mirror_files_exist() before \
             falling through to bundled spawn"
        );
        // The commit point: when mirror files exist, we must `return Ok(())`
        // BEFORE the agent_path / Command::spawn block.
        let mirror_check = body
            .find("system_mirror_files_exist()")
            .expect("system_mirror_files_exist() expected");
        let spawn_call = body
            .find("Command::new(&agent_path)")
            .expect("Command::new(&agent_path) expected");
        assert!(
            mirror_check < spawn_call,
            "spawn_and_watch ORDERING REGRESSION: mirror check (offset {mirror_check}) \
             must come BEFORE bundled Command::spawn (offset {spawn_call})"
        );

        // Confirm there's a return Ok(()) between the mirror check and
        // the bundled spawn — otherwise we fall through.
        let between = &body[mirror_check..spawn_call];
        assert!(
            between.contains("return Ok(())"),
            "spawn_and_watch must `return Ok(())` after handling the \
             mirror-files-exist branch, NOT fall through to bundled spawn. \
             v0.10.87 invariant. Body between checks: {between}"
        );
    }

    /// The update the app is offered is the release with its own
    /// platform's installers ("desktop", per platform), not the newest
    /// with the Go binaries ("version"). A platform the server names no
    /// release for gets no offer. Only a control plane that sends no
    /// "desktop" (up to v0.11.34) leaves it at "version".
    #[test]
    fn remote_version_is_the_release_with_this_platforms_app() {
        let body = r#"{"version":"v0.11.35","current":"v0.11.35","desktop":{"macos-aarch64":"v0.11.34","windows-x86_64":"v0.11.36","linux-x86_64":"v0.11.35"}}"#;
        assert_eq!(remote_version(body, "macos-aarch64").unwrap(), "v0.11.34");
        assert_eq!(remote_version(body, "windows-x86_64").unwrap(), "v0.11.36");
        assert_eq!(remote_version(body, "linux-x86_64").unwrap(), "v0.11.35");
        // No release has this platform's app: nothing to offer.
        assert_eq!(remote_version(body, "linux-aarch64").unwrap(), "");
        let none = r#"{"version":"v0.11.35","desktop":{}}"#;
        assert_eq!(remote_version(none, "windows-aarch64").unwrap(), "");
        let blank = r#"{"version":"v0.11.35","desktop":{"windows-aarch64":""}}"#;
        assert_eq!(remote_version(blank, "windows-aarch64").unwrap(), "");
        let old = r#"{"version":"v0.11.34","current":"v0.11.34"}"#;
        assert_eq!(remote_version(old, "macos-aarch64").unwrap(), "v0.11.34");
        assert!(remote_version("not json", "macos-aarch64").is_err());
        assert!(remote_version(r#"{"desktop":{"macos-aarch64":"v0.11.34"}}"#, "macos-aarch64").is_err());
    }

    /// The key the app looks itself up by is the one the server uses
    /// (distribution.go desktopPlatforms) and the stable asset names
    /// carry: "<os>-<arch>".
    #[test]
    fn desktop_platform_names_this_build() {
        let p = desktop_platform();
        assert_eq!(p, format!("{}-{}", std::env::consts::OS, std::env::consts::ARCH));
        let known = ["macos-aarch64", "windows-x86_64", "windows-aarch64", "linux-x86_64", "linux-aarch64"];
        if cfg!(any(
            all(target_os = "macos", target_arch = "aarch64"),
            all(any(target_os = "windows", target_os = "linux"), any(target_arch = "x86_64", target_arch = "aarch64"))
        )) {
            assert!(known.contains(&p.as_str()), "{p} is not a platform the server names");
        }
        let server = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../../../internal/api/distribution.go"))
            .expect("read distribution.go");
        for k in known {
            assert!(server.contains(&format!("\"{k}\":")), "distribution.go desktopPlatforms has no {k}");
        }
    }

    /// Tripwire: the install_update AppleScript must run `do script`
    /// BEFORE `activate`. Reverse order causes a chronic two-window
    /// glitch: when Terminal isn't already running, `activate` first
    /// launches Terminal with a default empty window, then `do script`
    /// opens a second window for the actual command. User-visible bug,
    /// reported on v0.10.85 desktop client. Reordering means the
    /// command runs in Terminal's initial window and `activate` just
    /// brings it forward.
    #[test]
    fn install_update_do_script_before_activate() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Find the AppleScript heredoc inside install_update. The
        // raw-string opener is unique enough to anchor on.
        let heredoc_open = "r#\"tell application \"Terminal\"";
        let start = src.find(heredoc_open).expect(
            "expected AppleScript heredoc (r#\"tell application \"Terminal\") in install_update"
        );
        // Heredoc closes with the matching r#"..."# delimiter.
        let after = &src[start..];
        let end = after.find("\"#").expect("heredoc end (\"#) not found");
        let script = &after[..end];

        let do_idx = script.find("do script").expect(
            "install_update AppleScript must call `do script`"
        );
        let act_idx = script.find("activate").expect(
            "install_update AppleScript must call `activate`"
        );
        assert!(
            do_idx < act_idx,
            "install_update ORDERING REGRESSION: `do script` (offset {do_idx}) must come BEFORE `activate` (offset {act_idx}) — reverse order opens TWO Terminal windows when Terminal isn't already running. Script: {script}"
        );
    }

    /// Tripwire: install_update + open_agent_logs must have non-macOS
    /// implementations that DON'T return a "macOS-only" Err. v0.11.20
    /// shipped with these as Err-only on Linux/Windows, surfacing
    /// "install_update_mac is macOS-only" as a visible error in
    /// Settings → Updates. This guards against regression — every
    /// command Settings.svelte invokes from a non-macOS-gated UI
    /// section must work cross-platform.
    #[test]
    fn cross_platform_commands_have_non_macos_impls() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");

        // 1. install_update must have a #[cfg(not(target_os = "macos"))]
        //    branch that calls openurl on /download (NOT returns Err).
        let install_update_start = src
            .find("fn install_update(")
            .expect("install_update function not found");
        let install_update_body = &src[install_update_start..];
        let install_update_end = install_update_body
            .find("\n}\n")
            .expect("install_update function body terminator not found");
        let install_update_src = &install_update_body[..install_update_end];
        assert!(
            install_update_src.contains("cfg(not(target_os = \"macos\"))"),
            "install_update missing non-macOS branch — Linux/Windows users would see macOS-only error"
        );
        assert!(
            install_update_src.contains("/download"),
            "install_update non-macOS branch must open /download in browser; install_update body: {install_update_src}"
        );
        assert!(
            !install_update_src.contains("\"install_update_mac is macOS-only\""),
            "install_update must not return the legacy macOS-only Err"
        );

        // 2. open_agent_logs must have a non-macOS impl that calls
        //    open_path on the config dir (NOT returns Err).
        let logs_start = src
            .find("fn open_agent_logs(")
            .expect("open_agent_logs function not found");
        let logs_body = &src[logs_start..];
        let logs_end = logs_body
            .find("\n}\n")
            .expect("open_agent_logs function body terminator not found");
        let logs_src = &logs_body[..logs_end];
        assert!(
            logs_src.contains("cfg(not(target_os = \"macos\"))"),
            "open_agent_logs missing non-macOS branch"
        );
        assert!(
            logs_src.contains("config_dir"),
            "open_agent_logs non-macOS branch must resolve + open the config_dir"
        );
        assert!(
            !logs_src.contains("\"open_agent_logs is macOS-only\""),
            "open_agent_logs must not return the legacy macOS-only Err"
        );
    }

    /// Tripwire: install_update is registered in the Tauri invoke
    /// handler under its new name (renamed from install_update_mac
    /// in v0.11.21).
    #[test]
    fn install_update_registered_in_invoke_handler() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let handler_start = src
            .find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler not found");
        let handler_body = &src[handler_start..];
        let handler_end = handler_body
            .find("])")
            .expect("invoke_handler closing ]) not found");
        let handler_src = &handler_body[..handler_end];
        assert!(
            handler_src.contains("install_update,") || handler_src.contains("install_update\n"),
            "install_update missing from invoke_handler — JS calls would fail"
        );
        assert!(
            !handler_src.contains("install_update_mac,"),
            "install_update_mac (legacy name) still registered; should be replaced by install_update"
        );
    }

    /// Self-hosted updates: the endpoint comes from the agent's enrollment
    /// record and lands in a shell command on macOS, so only a plain
    /// http(s) base URL passes the check.
    #[test]
    fn update_base_accepts_plain_control_plane_urls() {
        assert_eq!(
            update_base("https://hopssh.com").as_deref(),
            Ok("https://hopssh.com")
        );
        assert_eq!(
            update_base("https://hopssh.com/").as_deref(),
            Ok("https://hopssh.com")
        );
        assert_eq!(
            update_base("http://10.42.1.5:9473").as_deref(),
            Ok("http://10.42.1.5:9473")
        );
        assert_eq!(
            update_base("https://hop.example.org/prefix/").as_deref(),
            Ok("https://hop.example.org/prefix")
        );
        assert_eq!(
            update_base("http://[fd00::1]:9473").as_deref(),
            Ok("http://[fd00::1]:9473")
        );
    }

    #[test]
    fn update_base_refuses_hostile_endpoints() {
        for bad in [
            "",
            "https://",
            "https:///evil.example",
            "ftp://hop.example.org",
            "file:///etc/passwd",
            "javascript:alert(1)",
            "HTTPS://HOP.EXAMPLE.ORG",
            "https://hop.example.org; rm -rf ~",
            "https://hop.example.org/$(id)",
            "https://hop.example.org/`id`",
            "https://hop.example.org/x|nc attacker 9",
            "https://hop.example.org/x&&id",
            "https://hop.example.org/'x",
            "https://hop.example.org/\"x",
            "https://hop.example.org/x\\y",
            "https://hop.example.org/a b",
            "https://hop.example.org/a\nb",
            "https://hop.example.org/\u{0}",
            "https://user:pass@hop.example.org",
            "https://hop.example.org?next=1",
            "https://hop.example.org#frag",
            "https://hop.example.org:notaport",
            "https://hop.example.org:99999",
            "https://hop.example.org/%24(id)",
            "https://hop.example.org/<x>",
            "https://hop.example.org/{x}",
        ] {
            assert!(
                update_base(bad).is_err(),
                "hostile endpoint accepted: {bad:?}"
            );
        }
        let long = format!("https://hop.example.org/{}", "a".repeat(3000));
        assert!(update_base(&long).is_err(), "over-long endpoint accepted");
    }

    /// The macOS installer command sees the endpoint only inside single
    /// quotes, and an accepted endpoint cannot close them.
    #[test]
    fn install_command_quotes_the_endpoint() {
        assert_eq!(
            install_script_command("https://hopssh.com"),
            "curl -fsSL 'https://hopssh.com/install-mac.sh' | bash"
        );
        assert_eq!(
            install_script_command("https://hop.example.org/prefix"),
            "curl -fsSL 'https://hop.example.org/prefix/install-mac.sh' | bash"
        );
        let base = update_base("https://hop.example.org/a").expect("valid endpoint");
        let cmd = install_script_command(&base);
        assert_eq!(
            cmd.matches('\'').count(),
            2,
            "exactly one quoted URL: {cmd}"
        );
        assert!(!cmd.contains('"') && !cmd.contains('\\'), "{cmd}");
    }

    /// No enrollment endpoint means hopssh.com. A hostile one is refused
    /// before anything is opened, downloaded or run.
    #[test]
    fn resolve_update_base_defaults_to_hosted() {
        assert_eq!(
            resolve_update_base(None).as_deref(),
            Ok("https://hopssh.com")
        );
        assert_eq!(
            resolve_update_base(Some("")).as_deref(),
            Ok("https://hopssh.com")
        );
        assert_eq!(
            resolve_update_base(Some("http://10.42.1.5:9473")).as_deref(),
            Ok("http://10.42.1.5:9473")
        );
        assert!(resolve_update_base(Some("https://hop.example.org; id")).is_err());
    }

    #[test]
    fn version_check_url_is_checked_before_any_request() {
        assert_eq!(
            version_url("https://hop.example.org/").as_deref(),
            Ok("https://hop.example.org/version")
        );
        assert!(version_url("https://hop.example.org; id").is_err());
    }

    /// install_update resolves the endpoint first and builds the installer
    /// command from that checked value. The hosted URL is only a default.
    #[test]
    fn macos_installer_needs_https() {
        assert_eq!(
            macos_installer_command("http://10.42.1.5:9473"),
            None,
            "a plain-http control plane must not reach the curl | bash installer: whoever answers the request supplies the script, which then runs as root"
        );
        assert_eq!(macos_installer_command("http://localhost:9473"), None);
        assert_eq!(
            macos_installer_command("https://hop.example.org").as_deref(),
            Some("curl -fsSL 'https://hop.example.org/install-mac.sh' | bash")
        );
    }

    #[test]
    fn install_update_builds_from_the_checked_endpoint() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        let start = src
            .find("fn install_update(")
            .expect("install_update function not found");
        let body = &src[start..];
        let end = body
            .find("\n}\n")
            .expect("install_update function body terminator not found");
        let body = &body[..end];
        assert!(
            body.contains("resolve_update_base(endpoint.as_deref())"),
            "install_update must check the endpoint before using it: {body}"
        );
        assert!(
            body.contains("macos_installer_command(&base)"),
            "install_update must build the installer command from the checked base, and only over https"
        );
        assert!(
            !body.contains("hopssh.com/install-mac.sh"),
            "install_update must not hardcode the hosted installer URL"
        );
    }

    /// The Updates panel and the install button use the control plane the
    /// desktop is enrolled with; hopssh.com only when there is none.
    #[test]
    fn updates_follow_the_enrolled_control_plane() {
        let read = |name: &str| {
            std::fs::read_to_string(
                Path::new(env!("CARGO_MANIFEST_DIR"))
                    .join("..")
                    .join("src")
                    .join("lib")
                    .join(name),
            )
            .unwrap_or_else(|_| panic!("{name} must be readable"))
        };
        let updater = read("updater.svelte.ts");
        assert!(
            updater.contains("export function updateEndpoint("),
            "updater.svelte.ts must derive the endpoint from the enrollments"
        );
        assert!(
            updater.contains("const HOSTED_CONTROL_PLANE = 'https://hopssh.com'"),
            "the hosted fallback must be named once"
        );
        assert!(
            updater.contains("invoke<string>('check_remote_version', { endpoint })"),
            "manualCheck must ask the enrolled control plane"
        );
        assert!(
            !updater.contains("{ endpoint: 'https://hopssh.com' }"),
            "manualCheck must not hard-code hopssh.com"
        );
        let settings = read("Settings.svelte");
        assert!(
            settings
                .contains("invoke('install_update', { endpoint: updateEndpoint(agent.status) })"),
            "the install button must pass the enrolled endpoint"
        );
        assert!(
            settings.contains("{installHost}/download"),
            "the Settings copy must name the host the update comes from"
        );
    }

    /// Tripwire: open_external_url is registered + the Linux fallback
    /// chain is wired. v0.11.23 ships this command because Tauri's
    /// plugin-opener.openUrl delegates to xdg-open which silently
    /// exits 0 on Ubuntu + snap firefox setups (no
    /// ~/.config/mimeapps.list = no default registered = silent
    /// no-op). The fallback chain detects this case via xdg-settings
    /// and falls through to direct browser invocation (firefox,
    /// chromium, chrome, brave, vivaldi). User-visible bug — onboarding
    /// device-flow stuck on "We opened a browser tab" with nothing
    /// actually happening — guarded with this tripwire.
    #[test]
    fn open_external_url_has_linux_fallback_chain() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");

        // Command must be registered.
        let handler_start = src
            .find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler not found");
        let handler_body = &src[handler_start..];
        let handler_end = handler_body.find("])").expect("invoke_handler closing ]) not found");
        let handler_src = &handler_body[..handler_end];
        assert!(
            handler_src.contains("open_external_url"),
            "open_external_url must be registered in invoke_handler"
        );

        // The Linux fallback chain must include at least firefox + chromium
        // and must check xdg-settings before trusting xdg-open.
        let linux_fn_start = src
            .find("#[cfg(target_os = \"linux\")]\nfn open_url_with_fallback(")
            .expect("Linux open_url_with_fallback not found");
        let linux_fn_body = &src[linux_fn_start..];
        let linux_fn_end = linux_fn_body
            .find("\n}\n")
            .expect("Linux open_url_with_fallback body terminator not found");
        let linux_src = &linux_fn_body[..linux_fn_end];

        for browser in &["firefox", "chromium", "chrome"] {
            assert!(
                linux_src.contains(browser),
                "Linux fallback chain must include {browser} as a candidate"
            );
        }
        assert!(
            linux_src.contains("xdg-settings"),
            "Linux fallback must probe xdg-settings before trusting xdg-open"
        );
        assert!(
            linux_src.contains("default-web-browser"),
            "xdg-settings probe must check default-web-browser"
        );

        // open_external_url must validate http(s) scheme to prevent
        // arbitrary command injection through file:// or javascript:.
        let cmd_start = src
            .find("fn open_external_url(")
            .expect("open_external_url function not found");
        let cmd_body = &src[cmd_start..];
        let cmd_end = cmd_body
            .find("\n}\n")
            .expect("open_external_url body terminator not found");
        let cmd_src = &cmd_body[..cmd_end];
        assert!(
            cmd_src.contains("http://") && cmd_src.contains("https://"),
            "open_external_url must validate URL scheme (http:// + https://)"
        );
    }

    /// Tripwire: the WebView CSP `connect-src` must include
    /// https://hopssh.com so the Updates panel's manualCheck() fetch
    /// to /version succeeds. Without this, the WebView's CSP blocks
    /// the fetch and the UI shows "Load failed" with no diagnostic.
    /// User-visible enough to guard with a tripwire.
    #[test]
    fn tauri_conf_csp_allows_hopssh_com() {
        let conf_path =
            Path::new(env!("CARGO_MANIFEST_DIR")).join("tauri.conf.json");
        let conf = std::fs::read_to_string(&conf_path)
            .expect("tauri.conf.json must exist next to Cargo.toml");
        // Find the CSP string. Must include https://hopssh.com in the
        // connect-src directive (otherwise fetch from the WebView is
        // blocked and the Updates panel's manualCheck shows "Load
        // failed").
        assert!(
            conf.contains("https://hopssh.com"),
            "tauri.conf.json CSP must allow https://hopssh.com so the Updates panel's fetch to /version works. WebView CSP blocks fetches that aren't in connect-src."
        );
    }

    /// Tripwire: the hidden main window must keep running. Its page writes
    /// the tray's icon and lines and sends the notifications. By default
    /// macOS suspends a hidden page within seconds: after a login start the
    /// tray said "Connecting…" until the window was opened (2026-12-22).
    #[test]
    fn tauri_conf_keeps_the_hidden_window_running() {
        let conf: tauri::utils::config::Config =
            serde_json::from_str(include_str!("../tauri.conf.json")).expect("tauri.conf.json");
        let main = conf.app.windows.iter().find(|w| w.label == "main").expect("main window");
        assert!(
            matches!(
                main.background_throttling,
                Some(tauri::utils::config::BackgroundThrottlingPolicy::Disabled)
            ),
            "the main window needs \"backgroundThrottling\": \"disabled\""
        );
    }

    /// Tripwire: the main window must show on .app launch. The tray
    /// is for the menu only; the .app icon click should open the
    /// window like any standard macOS app. We tried "visible": false
    /// (pure menubar) once and immediately got user reports of "I
    /// open the .app and nothing happens" — the window was hidden
    /// and the only path to surface it was the tray's "Show hopssh".
    /// Don't go back to that.
    #[test]
    fn tauri_conf_main_window_visible_on_launch() {
        let conf_path =
            Path::new(env!("CARGO_MANIFEST_DIR")).join("tauri.conf.json");
        let conf = std::fs::read_to_string(&conf_path)
            .expect("tauri.conf.json must exist next to Cargo.toml");
        assert!(
            conf.contains("\"visible\": true"),
            "main window must have \"visible\": true — clicking the .app icon should open the window"
        );
        assert!(
            !conf.contains("\"visible\": false"),
            "main window must NOT have \"visible\": false"
        );
    }

    /// Tripwire (Phase N): the "Hide from Dock" toggle wires the
    /// activation policy at three lifecycle points. Missing any one
    /// leaves the user in a broken state (e.g. window-close with
    /// the toggle on but no policy demotion = Dock icon stays
    /// despite the user opting out). All three pairs of sentinel
    /// tokens must coexist in the source. Slicing the file by
    /// CloseRequested / Reopen blocks is brittle because of nested
    /// `}` braces in inner if-blocks; whole-file token checks are
    /// good enough — the deletion regressions we're guarding against
    /// would remove the tokens entirely.
    #[test]
    fn keep_in_dock_wired_at_all_lifecycle_points() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Toggle plumbing
        assert!(
            src.contains("set_keep_in_dock") && src.contains("get_keep_in_dock"),
            "Tauri commands set_keep_in_dock + get_keep_in_dock must be defined"
        );
        // Persistence
        assert!(
            src.contains("desktop-prefs.json") && src.contains("read_desktop_prefs"),
            "Persisted-pref helpers must reference the prefs file + reader"
        );
        // Both policy variants must be referenced — Accessory for
        // demotion, Regular for restoration.
        assert!(
            src.contains("ActivationPolicy::Accessory"),
            "Demotion to .Accessory missing — close-handler can't hide Dock icon"
        );
        assert!(
            src.contains("ActivationPolicy::Regular"),
            "Restoration to .Regular missing — Reopen + show_main_window can't bring Dock icon back"
        );
        // Lifecycle hooks: setup, CloseRequested, Reopen, show_main_window
        // must all exist (verified in earlier tripwires) and
        // hide_from_dock must be referenced from at least 3 distinct
        // call sites.
        let occurrences = src.matches("keep_in_dock").count();
        assert!(
            occurrences >= 3,
            "keep_in_dock should be referenced at >=3 call sites (setup + close + reopen). Got: {occurrences}"
        );
    }

    /// Tripwire (Phase O slice O1 — jargon rewrite): default-rendered
    /// copy in the user-facing Svelte components must NOT contain
    /// the protocol vocabulary that fails NN/g's jargon test for
    /// novice VPN users. Each token below has an industry-tested
    /// plain-English replacement landed in slice O1; a regression
    /// adding any of them back to default copy fails this test.
    /// Power-user details may live behind a `<details>` disclosure
    /// or in About; this scan is intentionally limited to the four
    /// top-of-mind components.
    #[test]
    fn user_facing_copy_has_no_protocol_jargon() {
        // Resolve frontend dir relative to src-tauri/Cargo.toml.
        let manifest = Path::new(env!("CARGO_MANIFEST_DIR"));
        let lib_dir = manifest.join("..").join("src").join("lib");
        let app_svelte = manifest.join("..").join("src").join("App.svelte");

        let targets = [
            ("App.svelte", app_svelte),
            ("Connected.svelte", lib_dir.join("Connected.svelte")),
            ("Disconnected.svelte", lib_dir.join("Disconnected.svelte")),
            ("Onboarding.svelte", lib_dir.join("Onboarding.svelte")),
            ("Settings.svelte", lib_dir.join("Settings.svelte")),
            ("SystemModeCTA.svelte", lib_dir.join("SystemModeCTA.svelte")),
        ];

        // Forbidden tokens. Substring-match — these strings should
        // not appear in default-rendered copy. Comments inside
        // <script> blocks DO contain them legitimately (architecture
        // notes), so we strip script blocks before scanning.
        //
        // Phase BB (v0.10.93) added the latter group from a full
        // copy audit. Each was found in user-facing surfaces and
        // replaced with plain-English wording. A regression that
        // re-introduces any of them fails this test.
        let forbidden = [
            "P2P",                            // status badge — replaced by plain "connected"
            "TUN:",                           // hero stat label — replaced by "Networking:"
            "data-plane",                     // banner title — humanized in BannerStrip
            "Bring mesh up",                  // Onboarding step → "Connect to network"
            "bring the mesh up",              // Onboarding completing/error states
            "Bringing the mesh up",           // Onboarding completing message
            "Restart hop-agent",              // Connected empty-peer offline message
            "local agent didn't respond",    // Disconnected hard-error
            "Hide hopssh from the Dock",      // Settings (renamed to "Show hopssh in Dock")
            "Triggers a one-time admin prompt", // Onboarding/SystemModeCTA footnote
            "Triggers an admin prompt",       // Settings subtitles
            "port collision",                 // Onboarding parallel-install warning
            // Platform-specific copy that leaked into Linux + Windows
            // builds. Replaced 2026-05-09 after the Linux user saw
            // "Reaching the hopssh agent on this Mac" on their
            // Ubuntu/aarch64 install. Use platform-neutral nouns:
            // "this device" / "your computer".
            "this Mac",                       // any user-facing reference
            "your Mac",                       // Settings autostart subtitle, SystemModeCTA, etc.
            // Phase NN+ (desktop shell): the Dock setting is "Keep hopssh in
            // the Dock", off by default. The old affirmative label, and the
            // false tray-click copy it came with, must not come back.
            "Show hopssh in Dock",
            "Click the menubar icon to open",
            // A click on the tray opens its menu (macOS, Windows) or does
            // nothing (Linux has no click events). It never opens the window.
            "Click the tray icon",
            "Click the menu bar icon",
            // One name for background mode, and no bundle or internal
            // jargon in the About panel (the wording pass, desktop shell).
            "Enable system-wide networking",
            "Setting up background mode",
            "system (background)",
            "bundled (.app)",
            "menubar",
            // Exit nodes (docs/wiki/decisions/exit-nodes.md, "Dashboard and
            // desktop"): the words the plain copy must avoid. "iptables"
            // is allowed. The check is a case-sensitive substring
            // match, so "NAT" also fails on any caps word that contains it.
            "NAT",
            "unsafe route",
            "masquerade",
            "0.0.0.0/0",
            "Nebula",
        ];
        // Forbidden ONLY in onboarding (the flow that exposes them):
        let onboarding_forbidden = ["Control plane"];

        for (name, path) in targets.iter() {
            let src = match std::fs::read_to_string(path) {
                Ok(s) => s,
                Err(_) => panic!("could not read {}", path.display()),
            };
            // Strip <script>…</script> so architectural comments
            // (which legitimately reference protocol terms) don't
            // trigger the scan. Cheap split: take everything after
            // the first </script> tag.
            let body = src.split("</script>").nth(1).unwrap_or(&src);
            for needle in &forbidden {
                assert!(
                    !body.contains(needle),
                    "{}: forbidden jargon token {:?} appears in default-rendered copy. Use a plain-English replacement (see Phase O slice O1 plan).",
                    name, needle
                );
            }
            if *name == "Onboarding.svelte" {
                for needle in &onboarding_forbidden {
                    assert!(
                        !body.contains(needle),
                        "{}: forbidden jargon token {:?} in default-rendered copy. Onboarding's `Control plane` legend was renamed to `Where do you want to connect?`.",
                        name, needle
                    );
                }
            }
        }

        // Rust source isn't scanned here — the regex-against-self
        // problem (the forbidden-tokens array would match its own
        // declaration) makes a self-aware tripwire fragile. The Rust
        // surface for user-facing strings is small (Err() returns from
        // Tauri commands that surface in JS error toasts); spot-check
        // via `git grep '"this Mac"' clients/desktop/src-tauri/src/`
        // before tagging a release.
    }

    /// Tripwire: macOS RunEvent::Reopen must show + focus the main
    /// window. Without this, clicking the Dock icon (while the app is
    /// running with the window hidden via Cmd-W) is a no-op. The
    /// red-dot Cmd-W close handler hides the window (see
    /// on_window_event), so Reopen is the only path back.
    #[test]
    fn run_event_reopen_shows_main_window() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        // Locate the .run(...) closure body.
        let block = src
            .split(".run(move |app_handle, event| match event")
            .nth(1)
            .expect("app.run handler must exist");
        // Truncate at the closing `});` of the run callback.
        let block = block
            .split("\n        });")
            .next()
            .unwrap_or(block);
        assert!(
            block.contains("RunEvent::Reopen"),
            "app.run must handle RunEvent::Reopen so Dock-icon clicks show the window. Block: {block}"
        );
        // The Reopen handler goes through show_main, the one helper every
        // path back to the window uses (it restores the Dock entry first).
        assert!(
            block.contains("show_main("),
            "Reopen handler must call show_main, the helper that shows the \"main\" window. Block: {block}"
        );
    }

    /// Tripwire: the tray menu must include a "Check for updates"
    /// item. Users repeatedly missed the corresponding Settings tab,
    /// so making it tray-discoverable is the user-driven design.
    #[test]
    fn tray_menu_has_check_for_updates() {
        let src = std::fs::read_to_string(file!())
            .expect("must be able to read lib.rs source for self-scan");
        assert!(
            src.contains("\"checkUpdate\""),
            "tray menu must include a checkUpdate menu item"
        );
        assert!(
            src.contains("Check for updates"),
            "tray menu must include a 'Check for updates' label"
        );
        assert!(
            src.contains("emit(\"tray-action\", \"checkUpdate\")"),
            "checkUpdate menu click must emit a tray-action event so the JS layer can route to Settings"
        );
    }

    /// Tripwire (locked in after the duplicate-tray-icon incident):
    /// tauri.conf.json MUST NOT declare a `trayIcon` block. Tauri 2
    /// does not dedupe trays by id — declarative + programmatic both
    /// register separate NSStatusItems on macOS, producing two icons
    /// in the menubar. The programmatic TrayIconBuilder in lib.rs::run
    /// is the single source of truth (loads the correct template,
    /// wires menu + click handlers, supports dynamic state swap).
    ///
    /// Reference: https://github.com/tauri-apps/tauri/issues/8982
    #[test]
    fn tauri_conf_has_no_declarative_tray_icon() {
        let conf_path =
            Path::new(env!("CARGO_MANIFEST_DIR")).join("tauri.conf.json");
        let conf = std::fs::read_to_string(&conf_path)
            .expect("tauri.conf.json must exist next to Cargo.toml");
        assert!(
            !conf.contains("\"trayIcon\""),
            "tauri.conf.json must NOT declare a trayIcon block — it produces \
             a duplicate NSStatusItem on macOS alongside the programmatic \
             TrayIconBuilder. See https://github.com/tauri-apps/tauri/issues/8982"
        );
    }

    /// Phase EE F1 tripwire: read_desktop_prefs MUST log a warning when
    /// JSON parsing fails. Pre-fix `unwrap_or_default()` silently
    /// swallowed the error, so a corrupt prefs file made user
    /// preferences ("Show in Dock", "Open on login") silently disappear.
    #[test]
    fn read_desktop_prefs_logs_on_parse_failure() {
        let src = std::fs::read_to_string(file!()).expect("lib.rs must be readable");
        // Locate the read_desktop_prefs body.
        let idx = src
            .find("fn read_desktop_prefs_at(")
            .expect("read_desktop_prefs_at function must exist");
        let body_end = src[idx..].find("\nfn ").unwrap_or(src.len() - idx);
        let body = &src[idx..idx + body_end];
        assert!(
            body.contains("[desktop-prefs] WARN"),
            "read_desktop_prefs must log a [desktop-prefs] WARN line on \
             parse failure (Phase EE F1). Pre-fix unwrap_or_default() \
             silently swallowed corruption."
        );
        assert!(
            !body.contains(".unwrap_or_default()"),
            "read_desktop_prefs must NOT use .unwrap_or_default() — it \
             masks JSON parse errors. Use unwrap_or_else(|e| ...) so the \
             corruption is visible in logs (Phase EE F1)."
        );
    }

    /// Phase EE F3 tripwire: the connect/disconnect button on Connected.svelte
    /// must carry a title attribute so disabled / busy states have user-visible
    /// explanations instead of a silent grey button.
    #[test]
    fn connected_button_has_title_attribute() {
        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Connected.svelte");
        let src = std::fs::read_to_string(&svelte_path)
            .expect("Connected.svelte must exist next to src-tauri");
        // Look for a `title={...}` near the `toggleConnect(e)` onclick.
        let idx = src.find("onclick={() => toggleConnect(e)}")
            .expect("Connected.svelte must have a connect/disconnect button");
        // Search backwards 600 chars for the title= attribute.
        let start = idx.saturating_sub(600);
        let region = &src[start..idx];
        assert!(
            region.contains("title="),
            "Connected.svelte's connect/disconnect button must have a \
             title attribute explaining its current state (Phase EE F3 — \
             tooltip on disabled/busy button)."
        );
    }

    /// Phase EE F5 tripwire: the post-uninstall view must auto-quit.
    /// Pre-fix the user had to click "Quit hopssh" manually while the
    /// rest of Settings (Preferences toggles) kept rendering above it.
    #[test]
    fn settings_post_uninstall_auto_quits() {
        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Settings.svelte");
        let src = std::fs::read_to_string(&svelte_path)
            .expect("Settings.svelte must exist");
        assert!(
            src.contains("uninstallCountdown"),
            "Settings.svelte must use uninstallCountdown for auto-quit \
             after uninstall (Phase EE F5)."
        );
        assert!(
            src.contains("doQuitApp()"),
            "Settings.svelte must call doQuitApp() from the auto-quit \
             countdown timer (Phase EE F5)."
        );
        // The blocking view (replaces the entire Settings panel) must
        // appear at the TOP of the panel template, before any other
        // sections. Source-scan the order — but only against the
        // template body (post-</script>) to avoid matching comment
        // text in the <script> block.
        let template_start = src.find("</script>")
            .expect("Settings.svelte must have a script tag");
        let template = &src[template_start..];
        let blocking_view = template.find("Closing automatically in")
            .expect("Phase EE F5 blocking view text must exist in template");
        // The Preferences section header text appears as `>Preferences<`
        // (between an HTML opening tag end and the next opening tag).
        let preferences_header = template.find(">\n          Preferences\n");
        if let Some(prefs_idx) = preferences_header {
            assert!(
                blocking_view < prefs_idx,
                "Phase EE F5: the post-uninstall blocking view must \
                 render BEFORE (and replace) the Preferences section, \
                 not as a sibling appended after it."
            );
        }
    }

    /// Phase EE F4 tripwire: Onboarding.svelte must surface the agent's
    /// specific error message when available, with an actionable
    /// fallback string otherwise (not just "Couldn't connect").
    #[test]
    fn onboarding_error_is_actionable() {
        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Onboarding.svelte");
        let src = std::fs::read_to_string(&svelte_path)
            .expect("Onboarding.svelte must exist");
        assert!(
            src.contains("Check that the control plane URL is correct"),
            "Onboarding.svelte must include an actionable fallback \
             message that points the user at the URL field (Phase EE F4)."
        );
    }

    /// "Remove old install" in onboarding runs a full uninstall: the
    /// background service, the command-line tool and every network the
    /// device has joined. It did so on one click, under a text that named
    /// none of that. It must say what goes, and ask a second time: the
    /// first button only opens the question, the removal runs from that
    /// question alone, and the question closes when the banner goes and
    /// when a removal ends. The question opens with focus on "Keep it".
    #[test]
    fn onboarding_remove_old_install_says_what_goes_and_asks_twice() {
        /// The text from the bracket at `open` to its match, brackets included.
        fn enclosed(src: &str, open: usize) -> &str {
            let (o, c) = match src.as_bytes()[open] {
                b'(' => (b'(', b')'),
                b'{' => (b'{', b'}'),
                other => panic!("expected a bracket at {open}, found {:?}", other as char),
            };
            let mut depth = 0usize;
            for (i, b) in src.bytes().enumerate().skip(open) {
                if b == o {
                    depth += 1;
                } else if b == c {
                    depth -= 1;
                    if depth == 0 {
                        return &src[open..=i];
                    }
                }
            }
            panic!("the bracket at {open} is never closed");
        }
        /// The statements at the top level of a `{ ... }` block. A `;`
        /// inside a bracket does not end one, and an `if` without braces
        /// is one statement, its condition in front of the body.
        fn top_level_statements(block: &str) -> Vec<String> {
            let inner = &block[1..block.len() - 1];
            let mut out = Vec::new();
            let mut cur = String::new();
            let mut depth = 0i32;
            for ch in inner.chars() {
                match ch {
                    '(' | '[' | '{' => depth += 1,
                    ')' | ']' | '}' => depth -= 1,
                    _ => {}
                }
                if ch == ';' && depth == 0 {
                    out.push(std::mem::take(&mut cur));
                } else {
                    cur.push(ch);
                }
            }
            out.push(cur);
            out.iter()
                .map(|s| s.trim().to_string())
                .filter(|s| !s.is_empty())
                .collect()
        }
        /// About forty bytes either side of `at`, cut on character boundaries.
        fn around(src: &str, at: usize) -> &str {
            let mut lo = at.saturating_sub(40);
            while !src.is_char_boundary(lo) {
                lo -= 1;
            }
            let mut hi = (at + 40).min(src.len());
            while !src.is_char_boundary(hi) {
                hi += 1;
            }
            &src[lo..hi]
        }
        /// Whether `word` occurs in `text` as a whole identifier.
        fn has_word(text: &str, word: &str) -> bool {
            let b = text.as_bytes();
            let ident = |c: u8| c.is_ascii_alphanumeric() || c == b'_' || c == b'$';
            text.match_indices(word).any(|(i, _)| {
                let end = i + word.len();
                (i == 0 || !ident(b[i - 1])) && (end == b.len() || !ident(b[end]))
            })
        }
        /// The initializer that starts at `from`: the text up to the `;`
        /// that ends it, at the bracket depth where it starts.
        fn initializer(script: &str, from: usize) -> &str {
            let mut depth = 0i32;
            for (i, ch) in script[from..].char_indices() {
                match ch {
                    '(' | '[' | '{' => depth += 1,
                    ')' | ']' | '}' => depth -= 1,
                    ';' if depth == 0 => return &script[from..from + i],
                    _ => {}
                }
            }
            &script[from..]
        }
        /// Whether the function `name` declared in `script`, as `function
        /// NAME(`, `const NAME =` or `let NAME =`, calls `.focus(`.
        fn focuses_in_declaration(script: &str, name: &str) -> bool {
            if let Some(at) = script.find(&format!("function {name}(")) {
                let params = at + "function ".len() + name.len();
                let after = params + enclosed(script, params).len();
                return script[after..]
                    .find('{')
                    .is_some_and(|b| enclosed(script, after + b).contains(".focus("));
            }
            [format!("const {name} ="), format!("let {name} =")]
                .iter()
                .filter_map(|decl| script.find(decl.as_str()).map(|at| at + decl.len()))
                .any(|from| initializer(script, from).contains(".focus("))
        }
        /// The file with its `//` line comments cut off. A `//` opens a
        /// comment only at the start of a line or after whitespace, so the
        /// `//` in `https://` inside a string survives.
        fn strip_line_comments(text: &str) -> String {
            text.lines()
                .map(|line| {
                    let b = line.as_bytes();
                    let cut = (0..b.len().saturating_sub(1))
                        .find(|&i| {
                            b[i] == b'/'
                                && b[i + 1] == b'/'
                                && (i == 0 || b[i - 1].is_ascii_whitespace())
                        })
                        .unwrap_or(b.len());
                    &line[..cut]
                })
                .collect::<Vec<_>>()
                .join("\n")
        }

        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Onboarding.svelte");
        // Line comments go first: a comment is not code, so a comment that
        // names runReset or holds a stray bracket must not fail this.
        // One space for any run of whitespace: a re-wrapped paragraph
        // must not fail this.
        let raw = std::fs::read_to_string(&svelte_path).expect("Onboarding.svelte must exist");
        let src = strip_line_comments(&raw)
            .split_whitespace()
            .collect::<Vec<_>>()
            .join(" ");
        let markup_at = src
            .find("</script>")
            .expect("Onboarding.svelte must have a script block");
        let (script, markup) = src.split_at(markup_at);

        // The second step runs from {#if confirmingReset} to {:else}; the
        // first button sits in the {:else} branch.
        let guard = markup
            .find("{#if confirmingReset}")
            .expect("the removal must sit behind a second step (confirmingReset)");
        let else_at = guard
            + markup[guard..]
                .find("{:else}")
                .expect("the second step must have an {:else} branch");
        let close_at = else_at
            + markup[else_at..]
                .find("{/if}")
                .expect("the second step must close with {/if}");
        let first_step = &markup[else_at..close_at];
        let second_step = &markup[guard..else_at];

        // runReset is called from one place only: the Remove it all button
        // in the second step. A helper in the script or an $effect would
        // run the removal without the second click. The definition is the
        // one exempt occurrence; a name inside a longer identifier is not
        // a call.
        let bytes = src.as_bytes();
        let is_ident = |b: u8| b.is_ascii_alphanumeric() || b == b'_' || b == b'$';
        let def_at = src
            .find("function runReset(")
            .expect("runReset must be defined");
        let definition = def_at + "function ".len();
        let calls: Vec<usize> = src
            .match_indices("runReset")
            .map(|(i, _)| i)
            .filter(|&i| {
                let end = i + "runReset".len();
                let whole = (i == 0 || !is_ident(bytes[i - 1]))
                    && (end == bytes.len() || !is_ident(bytes[end]));
                whole && i != definition
            })
            .collect();
        let remove_text = second_step
            .find("Remove it all")
            .expect("the second step must have the Remove it all button");
        let remove_open = markup_at
            + guard
            + second_step[..remove_text]
                .rfind("<button")
                .expect("Remove it all must sit in a button");
        let remove_close = markup_at
            + guard
            + remove_text
            + second_step[remove_text..]
                .find("</button>")
                .expect("the Remove it all button must close")
            + "</button>".len();
        let elsewhere: Vec<&str> = calls
            .iter()
            .filter(|&&i| i < remove_open || i >= remove_close)
            .map(|&i| around(&src, i))
            .collect();
        assert!(
            elsewhere.is_empty(),
            "runReset may be called only from the Remove it all button, \
             and it is also called here: {elsewhere:?}"
        );
        assert_eq!(
            calls.len(),
            1,
            "the Remove it all button must call runReset, and no other place may"
        );
        assert!(
            first_step.contains("confirmingReset = true"),
            "the first button must only open the question (confirmingReset = true)"
        );

        // The question closes when the banner goes, so it never comes back
        // already open after the user has left and returned.
        let closes_with_banner = script.match_indices("$effect(").any(|(i, _)| {
            let body = enclosed(script, i + "$effect".len());
            body.contains("confirmingReset = false")
                && body.contains("parallelInstall")
                && body.contains("stage")
        });
        assert!(
            closes_with_banner,
            "an $effect must clear confirmingReset when the banner goes \
             (parallelInstall gone, or stage past idle and error)"
        );

        // A removal that ends, with or without an error, closes the question.
        // The close must be a statement of the finally block itself: behind
        // an `if` it would stay open after a failure.
        let run_open = def_at + script[def_at..].find('{').expect("runReset must have a body");
        let run_body = enclosed(script, run_open);
        let run_range = run_open..run_open + run_body.len();
        // The command is invoked from runReset and nowhere else. Only a
        // quoted literal is the call: a name in a comment or in plain text
        // does not count.
        let literal: Vec<usize> = ['\'', '"', '`']
            .iter()
            .flat_map(|&q| {
                let quoted = format!("{q}uninstall_hopssh_full{q}");
                src.match_indices(quoted.as_str())
                    .map(|(i, _)| i)
                    .collect::<Vec<_>>()
            })
            .collect();
        assert_eq!(
            literal.len(),
            1,
            "the quoted command 'uninstall_hopssh_full' must occur once in \
             Onboarding.svelte, inside runReset; it occurs {} times: {:?}",
            literal.len(),
            literal.iter().map(|&i| around(&src, i)).collect::<Vec<_>>()
        );
        assert!(
            run_range.contains(&literal[0]),
            "the command must be invoked from runReset, but its one quoted \
             occurrence is outside it: {:?}",
            around(&src, literal[0])
        );
        let fin_at = run_body
            .find("finally")
            .expect("runReset must have a finally block");
        let fin_block = enclosed(
            run_body,
            fin_at + run_body[fin_at..].find('{').expect("finally must have a block"),
        );
        let statements = top_level_statements(fin_block);
        assert!(
            statements
                .iter()
                .any(|s| s.split_whitespace().collect::<String>() == "confirmingReset=false"),
            "runReset's finally must close the question with its own statement \
             (confirmingReset = false at the top level of the block), so a failed \
             removal does not leave it open; its statements are {statements:?}"
        );
        // The block runs to its end on every path: a return, throw, break or
        // continue among its statements can skip the close above.
        let exits: Vec<&String> = statements
            .iter()
            .filter(|s| {
                ["return", "throw", "break", "continue"]
                    .iter()
                    .any(|word| has_word(s.as_str(), word))
            })
            .collect();
        assert!(
            exits.is_empty(),
            "runReset's finally must run to its end: a return, throw, break or \
             continue among its statements can skip the close; the statements \
             that exit are {exits:?}"
        );

        // The question opens with focus on Keep it, the safe choice: the
        // button carries an attach whose function focuses its node.
        let keep_text = second_step
            .find("Keep it")
            .expect("the second step must have the Keep it button");
        let keep_open = second_step[..keep_text]
            .rfind("<button")
            .expect("Keep it must sit in a button");
        let keep_close = keep_text
            + second_step[keep_text..]
                .find("</button>")
                .expect("the Keep it button must close")
            + "</button>".len();
        let keep_btn = &second_step[keep_open..keep_close];
        // The attach is a function name (declared as a function, or as a
        // const or let), or a function written in place in the attach.
        let attach = match keep_btn.find("{@attach") {
            Some(at) => enclosed(keep_btn, at)
                .strip_prefix("{@attach")
                .and_then(|rest| rest.strip_suffix('}'))
                .unwrap_or("")
                .trim(),
            None => "",
        };
        let named = !attach.is_empty()
            && attach.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'$');
        let focuses = if named {
            focuses_in_declaration(script, attach)
        } else {
            attach.contains(".focus(")
        };
        assert!(
            focuses,
            "the Keep it button must carry an {{@attach}} whose function focuses \
             its node, so the question opens with focus on the safe choice; \
             the attach it carries is {attach:?} (empty when it carries none)"
        );

        for needle in [
            "every network joined with them",
            "offline in the dashboard",
            "join again",
        ] {
            assert!(
                src.contains(needle),
                "the removal warning must say {needle:?}"
            );
        }
    }

    /// Phase II.3 tripwire: open_terminal_webview must be registered
    /// in invoke_handler + Connected.svelte must invoke it. Replaces
    /// the Phase II osascript SSH tripwires (open_ssh_to_peer was
    /// dropped in v0.11.3 — its UX wasn't consistent with the
    /// dashboard's xterm.js terminal).
    #[test]
    fn terminal_webview_command_is_wired() {
        let src = std::fs::read_to_string(file!())
            .expect("lib.rs must be readable");
        let invoke_idx = src.find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler block must exist");
        let block_end = src[invoke_idx..]
            .find("])")
            .expect("invoke_handler block must close");
        let block = &src[invoke_idx..invoke_idx + block_end];
        assert!(
            block.contains("open_terminal_webview"),
            "Phase II.3: open_terminal_webview must be registered in invoke_handler."
        );
        assert!(
            !block.contains("open_ssh_to_peer"),
            "Phase II.3: the obsolete osascript SSH command \
             open_ssh_to_peer must NOT be in invoke_handler — it was \
             dropped in v0.11.3 in favor of the dashboard webview path."
        );

        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Connected.svelte");
        let svelte_src = std::fs::read_to_string(&svelte_path)
            .expect("Connected.svelte must exist");
        assert!(
            svelte_src.contains("invoke('open_terminal_webview'"),
            "Phase II.3: Connected.svelte must invoke open_terminal_webview \
             from a per-peer Terminal button handler."
        );
        assert!(
            !svelte_src.contains("invoke('open_ssh_to_peer'"),
            "Phase II.3: Connected.svelte must NOT invoke the obsolete \
             open_ssh_to_peer command — replaced by Terminal button."
        );
    }

    /// Phase II.3 tripwire: open_terminal_webview must validate inputs
    /// (UUID-shape for IDs, http(s):// prefix for endpoint) before
    /// formatting them into a URL or constructing a webview window.
    /// Without these gates, a malformed nodeId string would break
    /// URL parsing OR (worse) be embedded into a URL the webview
    /// then opens.
    #[test]
    fn terminal_webview_validates_input() {
        let src = std::fs::read_to_string(file!())
            .expect("lib.rs must be readable");
        let idx = src.find("async fn open_terminal_webview(")
            .expect("open_terminal_webview must exist");
        let body_end = src[idx..].find("\nfn ").unwrap_or(src.len() - idx);
        let body = &src[idx..idx + body_end];
        assert!(
            body.contains("invalid endpoint"),
            "open_terminal_webview must reject endpoints not starting with http(s)://."
        );
        assert!(
            body.contains("invalid networkId"),
            "open_terminal_webview must reject non-UUID-shaped networkId."
        );
        assert!(
            body.contains("invalid nodeId"),
            "open_terminal_webview must reject non-UUID-shaped nodeId."
        );
        // The is_uuid_like helper enforces the 36-char + dash-positions invariant.
        assert!(
            src.contains("fn is_uuid_like(s: &str) -> bool"),
            "Phase II.3: is_uuid_like helper must exist (UUID-shape \
             validation guard for IDs going into URLs)."
        );
    }

    /// Phase II.3 tripwire: peerDetailWithInfo on the agent side must
    /// surface NodeID + IsLighthouse + OS so the desktop client's
    /// Terminal button (and lighthouse special-casing) have the data
    /// they need.
    #[test]
    fn local_api_peer_detail_includes_terminal_fields() {
        // Phase NN: local_api.go moved from cmd/agent to internal/client.
        let local_api = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("..")
            .join("..")
            .join("internal")
            .join("client")
            .join("local_api.go");
        let src = std::fs::read_to_string(&local_api)
            .expect("internal/client/local_api.go must be readable");
        for needle in &[
            "type peerDetailWithInfo struct",
            "NodeID string",
            "IsLighthouse bool",
            "OS string",
            "entry.NodeID = info.NodeID",
            "entry.OS = info.OS",
        ] {
            assert!(
                src.contains(needle),
                "Phase II.3: internal/client/local_api.go must contain {:?} \
                 — peerDetailWithInfo wires NodeID/IsLighthouse/OS \
                 to /local/peers responses.",
                needle
            );
        }
    }

    /// Phase II.4 tripwire: peers list must show OS as brand-mark
    /// SVG icons with `title` attribute (native HTML tooltip — the
    /// desktop client has no shadcn dep so this is the native
    /// tooltip primitive). The dashboard equivalent at
    /// frontend/src/lib/components/os-icon.svelte uses shadcn Tooltip;
    /// both render the SAME SVG paths so visual consistency holds.
    ///
    /// Lifecycle: Phase II.2 shipped icons; Phase II.3 reverted to
    /// text for dashboard parity; Phase II.4 brought icons back to
    /// BOTH surfaces (with tooltips on both) for visual density.
    /// Tripwire enforces:
    /// (a) brand-mark SVGs present per OS branch
    /// (b) `title=` attribute on each branch (native tooltip)
    /// (c) no row for the lighthouse (it is not one of the user's
    ///     devices), and no Terminal button for an offline device
    #[test]
    fn peer_row_uses_os_icons_with_native_tooltip() {
        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Connected.svelte");
        let src = std::fs::read_to_string(&svelte_path)
            .expect("Connected.svelte must exist");
        // Per-OS branches present.
        for needle in &[
            "{#if p.os === 'darwin'}",
            "{:else if p.os === 'linux'}",
            "{:else if p.os === 'windows'}",
        ] {
            assert!(
                src.contains(needle),
                "Phase II.4: Connected.svelte must render OS via per-\
                 OS branches. Missing: {}",
                needle
            );
        }
        // Native HTML tooltip on each known-OS branch (title=).
        for needle in &[
            "title=\"macOS\"",
            "title=\"Linux\"",
            "title=\"Windows\"",
        ] {
            assert!(
                src.contains(needle),
                "Phase II.4: Connected.svelte must include native \
                 title-attribute tooltip on the OS icon. Missing: {}",
                needle
            );
        }
        // Brand-mark SVGs present (signature path-data fragments
        // that uniquely identify each logo).
        assert!(
            src.contains("M17.05 12.04c-.03-3.18 2.6-4.7"),
            "Phase II.4: Connected.svelte must include the macOS \
             (Apple) SVG brand mark."
        );
        assert!(
            src.contains("M3 5.5L10.5 4.5V11"),
            "Phase II.4: Connected.svelte must include the Windows \
             SVG brand mark."
        );
        // The lighthouse is not one of the user's devices: the list has no
        // row for it (devicesOf leaves it out, tested in
        // frontend/tests/desktop-status.test.mjs).
        assert!(
            !src.contains("isLighthouse"),
            "Connected.svelte must not render a row for the lighthouse: \
             it is not one of the user's devices."
        );
        // The Terminal button (II.3) only for a device that is online: an
        // offline one has no shell to attach to.
        assert!(
            src.contains("{#if p.state !== 'offline'}\n                      <button"),
            "Connected.svelte must hide the Terminal button for offline devices."
        );
    }

    /// Phase HH tripwire: Connected.svelte must include a DNS records
    /// section that flattens peer dnsHostname + customDnsNames into a
    /// single list. Today's read-only cut — write operations (create/
    /// delete) live in the dashboard until the agent gains admin-level
    /// auth to the server's DNS endpoints (out of scope for current
    /// architecture).
    #[test]
    fn dns_records_section_exists() {
        let svelte_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Connected.svelte");
        let src = std::fs::read_to_string(&svelte_path)
            .expect("Connected.svelte must exist");
        assert!(
            src.contains("DNS records"),
            "Phase HH: Connected.svelte must include a 'DNS records' \
             section header."
        );
        assert!(
            src.contains("Manage in dashboard"),
            "Phase HH: Connected.svelte must have a 'Manage in \
             dashboard' link for DNS record write operations \
             (acknowledges the cut to read-only)."
        );
    }

    /// The app manages `Arc<AppState>`. A command that asks for any other
    /// state fails every call with "state not managed": Copy diagnostic info
    /// asked for `State<AppState>` from v0.10.99 on.
    #[test]
    fn commands_ask_for_the_managed_state() {
        let src = std::fs::read_to_string(file!()).expect("lib.rs must be readable");
        let code = &src[..src.find("#[cfg(test)]\nmod tests {").expect("test module")];
        let mut seen = 0;
        for (i, _) in code.match_indices("State<") {
            // `State<` as a word: not the end of another name (AppState<...).
            if code[..i].ends_with(|c: char| c.is_alphanumeric() || c == '_') {
                continue;
            }
            let mut rest = code[i + "State<".len()..].trim_start();
            // A lifetime first, written any way: State<'_, …>, State<'r, …>.
            if rest.starts_with('\'') {
                rest = rest[rest.find(',').expect("lifetime, then the type") + 1..].trim_start();
            }
            let asked = &rest[..rest.find('\n').unwrap_or(rest.len())];
            assert!(
                rest.starts_with("Arc<AppState>>"),
                "a command asks for State<{asked}: the app manages Arc<AppState> only"
            );
            seen += 1;
        }
        assert!(
            seen >= 3,
            "found {seen} commands that take the state; the scan is wrong"
        );
        // And the app does manage Arc<AppState>, the one it hands out.
        let live = |want: &str| code.lines().any(|l| l.trim() == want);
        assert!(
            live("let app_state = Arc::new(AppState::default());") && live(".manage(app_state)"),
            "the app must manage the Arc<AppState> it clones for the agent"
        );
    }

    /// The tray menu opens with one disabled line per network, in the
    /// window's words (Linux trays show no tooltip: there it is the only
    /// status outside the window). JS sends the lines with every report, every
    /// 5 s; the menu is rebuilt only when one changes, since a rebuild can
    /// close a menu the user has open.
    #[test]
    fn tray_menu_starts_with_the_status_lines() {
        let all = std::fs::read_to_string(file!()).expect("lib.rs must be readable");
        // The code only: this test's own strings would match themselves.
        let src = &all[..all.find("#[cfg(test)]\nmod tests {").expect("test module")];
        let f = src
            .find("fn build_tray_menu<")
            .expect("build_tray_menu must exist");
        let menu = &src[f..];
        let menu = &menu[..menu.find("\n}\n").expect("end of build_tray_menu")];
        let status = menu
            .find("format!(\"status-{i}\")")
            .expect("one menu item per status line");
        let item = &menu[status..];
        let item = &item[..item.find(")?").expect("end of the status item")];
        // Laid out any way: the arguments without spaces or line breaks.
        let args: String = item.chars().filter(|c| !c.is_whitespace()).collect();
        assert!(
            args.contains(",line,false,"),
            "status lines must be disabled: they say, they don't do. Item: {item}"
        );
        // The order is the order of `items`, not of the declarations.
        let first = menu
            .find("for item in &status")
            .expect("the status lines go into items");
        assert!(
            first
                < menu
                    .find("items.extend([")
                    .expect("the actions go into items"),
            "the status lines come first"
        );
        let run = &src[src.find("pub fn run()").expect("run")..];
        let tray = run
            .find("TrayIconBuilder::with_id(\"main\")")
            .expect("tray builder");
        assert!(
            run[..tray].contains("let menu = build_tray_menu("),
            "setup must build the boot menu with build_tray_menu, before the tray"
        );
        let c = src
            .find("fn set_tray_status_lines(")
            .expect("set_tray_status_lines must exist");
        let cmd = &src[c..];
        let cmd = &cmd[..cmd.find("\n}\n").expect("end of set_tray_status_lines")];
        let same = cmd
            .find("if *last == lines {")
            .expect("compare with the lines shown");
        let set = cmd.find(".set_menu(").expect("set the new menu");
        assert!(same < set, "an unchanged report must not rebuild the menu");
        let guard: String = cmd[same + "if *last == lines {".len()..]
            .chars()
            .filter(|c| !c.is_whitespace())
            .take("returnOk(());}".len())
            .collect();
        assert_eq!(
            guard, "returnOk(());}",
            "an unchanged report must return before the rebuild"
        );
        assert!(
            cmd.contains("*last = lines"),
            "remember what the menu shows"
        );
        let invoke = src
            .find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler block must exist");
        let block = &src[invoke..invoke + src[invoke..].find("])").expect("block end")];
        assert!(
            block.contains("set_tray_status_lines"),
            "set_tray_status_lines must be registered"
        );
    }

    /// The app posts OS notifications (a network down for a minute, and back;
    /// the rule is notificationsFor in device-status.ts). The plugin must be
    /// a dependency, initialised, allowed to the window, and both paths that
    /// take a new status must feed the rule and the tray menu.
    #[test]
    fn notifications_and_tray_lines_are_wired() {
        let dir = Path::new(env!("CARGO_MANIFEST_DIR"));
        let read = |p: std::path::PathBuf| {
            std::fs::read_to_string(&p).unwrap_or_else(|e| panic!("{}: {e}", p.display()))
        };
        assert!(read(dir.join("Cargo.toml")).contains("tauri-plugin-notification = \"2\""));
        let all = std::fs::read_to_string(file!()).unwrap();
        // The code only: this test's own strings would match themselves.
        let code = &all[..all.find("#[cfg(test)]\nmod tests {").expect("test module")];
        assert!(
            code.lines()
                .any(|l| l.trim() == ".plugin(tauri_plugin_notification::init())"),
            "the notification plugin must be initialised (a live line, not a comment)"
        );
        assert!(
            read(dir.join("capabilities/default.json")).contains("\"notification:default\""),
            "the window must be allowed to post notifications"
        );
        assert!(read(dir.join("../package.json")).contains("\"@tauri-apps/plugin-notification\""));
        let stores = read(dir.join("../src/lib/stores.svelte.ts"));
        // Live calls only: a commented-out one does not count.
        let calls = |call: &str| {
            stores
                .lines()
                .filter(|l| l.trim_start().starts_with(call))
                .count()
        };
        assert_eq!(
            calls("void syncNotifications("),
            2,
            "notifications must be fed on both paths that take a new status (the SSE report and refresh)"
        );
        assert_eq!(
            calls("void syncTray("),
            4,
            "the tray must follow both paths that take a new status and both that fail to reach the agent"
        );
        // The failed tries carry since when the agent is down: without it
        // the tray keeps the last report's "Connected".
        assert_eq!(
            calls("void syncTray(this.status, this.firstFailureAt);"),
            2,
            "both paths that fail to reach the agent must say since when"
        );
        assert!(
            stores
                .lines()
                .any(|l| l.trim_start().starts_with("? makeTraySync(")),
            "the tray must be driven by makeTraySync (tray.ts), which turns it with the window"
        );
        for call in [
            "invoke('set_tray_tooltip'",
            "invoke('set_tray_state'",
            "invoke('set_tray_status_lines'",
        ] {
            assert_eq!(
                calls(call),
                1,
                "{call} must be sent, once, from a live line"
            );
        }
    }

    /// Phase GG tripwire: open_agent_logs + copy_diagnostic_info must
    /// be registered in invoke_handler — without registration the
    /// diagnostic buttons in Settings throw "command not found" at
    /// runtime instead of compile time.
    #[test]
    fn diagnostic_commands_are_registered() {
        let src = std::fs::read_to_string(file!())
            .expect("lib.rs must be readable");
        let invoke_idx = src.find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler block must exist");
        let block_end = src[invoke_idx..]
            .find("])")
            .expect("invoke_handler block must close");
        let block = &src[invoke_idx..invoke_idx + block_end];
        for cmd in &["open_agent_logs", "copy_diagnostic_info"] {
            assert!(
                block.contains(cmd),
                "Phase GG: '{}' must be registered in invoke_handler — \
                 the Settings → About diagnostic buttons depend on it.",
                cmd
            );
        }
    }

    /// Phase FF tripwire: Activity.svelte must exist and be wired into
    /// App.svelte's view router. The buffered SSE events (capped at 200
    /// in stores.svelte.ts) are useless without a UI surface.
    #[test]
    fn activity_view_is_wired_into_app() {
        let activity_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("lib")
            .join("Activity.svelte");
        assert!(
            activity_path.exists(),
            "Phase FF: clients/desktop/src/lib/Activity.svelte must \
             exist — without it the SSE event buffer in \
             stores.svelte.ts::events has no UI surface."
        );

        let app_path = Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("..")
            .join("src")
            .join("App.svelte");
        let app_src = std::fs::read_to_string(&app_path)
            .expect("App.svelte must exist");
        assert!(
            app_src.contains("import Activity from './lib/Activity.svelte'"),
            "App.svelte must import Activity.svelte (Phase FF)."
        );
        assert!(
            app_src.contains("view === 'activity'"),
            "App.svelte's view router must handle the 'activity' view \
             (Phase FF)."
        );
        assert!(
            app_src.contains(">\n        Activity\n      </button>"),
            "App.svelte must render an Activity tab button (Phase FF)."
        );
    }

    // ---- Signed in-app updates (desktop) ------------------------------------
    //
    // The control plane offers a release at /desktop/update. The updater
    // plugin checks its minisign signature with the key compiled in from
    // updater.pub and installs it. The WebView never calls the plugin's JS API.

    /// The address the plugin reads: the contract with the control plane.
    const EXPECTED_ROUTE: &str = "https://hopssh.com/desktop/update?target={{target}}&arch={{arch}}&bundle={{bundle_type}}&current={{current_version}}";

    /// lib.rs before the test module.
    fn production_source() -> String {
        let src = std::fs::read_to_string(file!()).expect("lib.rs must be readable");
        src[..src.find("#[cfg(test)]\nmod tests {").expect("test module")].to_string()
    }

    /// The function whose head is `head`, from its first line to its closing
    /// brace at column 0.
    fn function_source(head: &str) -> String {
        let src = production_source();
        let start = src
            .find(head)
            .unwrap_or_else(|| panic!("{head} must exist in lib.rs"));
        let rest = &src[start..];
        let end = rest
            .find("\n}\n")
            .unwrap_or_else(|| panic!("{head} must end"));
        rest[..end + 2].to_string()
    }

    /// A file under clients/desktop/src/lib.
    fn frontend_source(name: &str) -> String {
        std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR"))
                .join("..")
                .join("src")
                .join("lib")
                .join(name),
        )
        .unwrap_or_else(|_| panic!("{name} must be readable"))
    }

    /// `src` from `head` through the first `end` after it.
    fn section<'a>(src: &'a str, head: &str, end: &str) -> &'a str {
        let start = src
            .find(head)
            .unwrap_or_else(|| panic!("{head} must exist"));
        let rest = &src[start..];
        let stop = rest
            .find(end)
            .unwrap_or_else(|| panic!("{head} must end with {end:?}"));
        &rest[..stop + end.len()]
    }

    #[test]
    fn in_app_update_route_is_the_control_plane_route_with_the_plugin_variables() {
        let key = Some("dW50cnVzdGVkIGNvbW1lbnQ6IHRlc3Q=");
        assert_eq!(
            in_app_update_url(key, "https://hopssh.com").as_deref(),
            Some(EXPECTED_ROUTE),
            "the address is the contract with the control plane"
        );
        let own = in_app_update_url(key, "https://hopssh.example.net:9473")
            .expect("an https base with a key is served in-app");
        assert!(
            own.starts_with("https://hopssh.example.net:9473/desktop/update?"),
            "{own}"
        );
        let parsed: tauri::Url = own.parse().expect("the address must parse as a URL");
        assert_eq!(parsed.path(), "/desktop/update");
    }

    #[test]
    fn in_app_update_is_off_without_a_key_or_over_plain_http() {
        assert_eq!(
            in_app_update_url(None, "https://hopssh.com"),
            None,
            "no key compiled in: in-app updates are off"
        );
        assert_eq!(
            in_app_update_url(Some(""), "https://hopssh.com"),
            None,
            "an empty key is no key"
        );
        assert_eq!(
            in_app_update_url(Some("dW50"), "http://192.168.23.5:9473"),
            None,
            "the plugin refuses plain http, so that control plane keeps the install page"
        );
    }

    #[test]
    fn desktop_update_check_resolves_the_endpoint_before_it_builds_an_address() {
        let body = function_source("async fn desktop_update_check(");
        let base = body
            .find("resolve_update_base(")
            .expect("desktop_update_check must resolve the endpoint");
        let address = body
            .find("in_app_update_url(")
            .expect("desktop_update_check must build the address");
        assert!(
            base < address,
            "the endpoint must be checked (offset {base}) before the address is built (offset {address})"
        );
        assert!(
            resolve_update_base(Some("https://hopssh.com/?x=1")).is_err(),
            "a query on the endpoint is refused"
        );
        assert!(
            resolve_update_base(Some("https://evil.example'; curl x #")).is_err(),
            "a shell character in the endpoint is refused"
        );
    }

    #[test]
    fn desktop_update_commands_are_registered() {
        let src = production_source();
        let start = src
            .find("invoke_handler(tauri::generate_handler![")
            .expect("invoke_handler must exist");
        let block = &src[start..];
        let block = &block[..block.find("])").expect("invoke_handler must close")];
        for cmd in ["desktop_update_check", "desktop_update_install"] {
            assert!(
                block.contains(cmd),
                "{cmd} must be registered in invoke_handler, or the WebView's call fails"
            );
        }
    }

    #[test]
    fn desktop_update_commands_are_async() {
        let src = production_source();
        for cmd in ["desktop_update_check", "desktop_update_install"] {
            assert!(
                src.contains(&format!("async fn {cmd}(")),
                "{cmd} must be async: a sync command runs on the main thread, and the plugin's macOS install waits for that thread"
            );
        }
    }

    #[test]
    fn desktop_update_stops_the_bundled_agent_when_the_plugin_exits() {
        let body = function_source("async fn check_signed_update(");
        let hook = section(&body, ".on_before_exit(", ".build()");
        assert!(
            hook.contains("cleanup_before_exit()"),
            "the hook replaces the plugin's own, so it must keep its cleanup: {hook}"
        );
        assert!(
            hook.contains("shutdown_agent()"),
            "the hook must stop the bundled agent: on Windows the installer runs and the app exits there: {hook}"
        );
    }

    #[test]
    fn desktop_update_install_stops_the_agent_before_the_restart() {
        let body = function_source("async fn desktop_update_install(");
        let at = |needle: &str| {
            body.find(needle)
                .unwrap_or_else(|| panic!("{needle} must be in desktop_update_install"))
        };
        let install = at("download_and_install(");
        let refresh = at("refresh_background_service");
        let stop = at("shutdown_agent()");
        let restart = at("app.restart()");
        assert!(
            install < refresh && refresh < stop && stop < restart,
            "the order must be install, refresh the service, stop the bundled agent, restart (offsets {install}, {refresh}, {stop}, {restart})"
        );
    }

    #[test]
    fn background_service_refresh_runs_only_with_the_service_installed() {
        let body = function_source("fn refresh_background_service(");
        assert!(
            body.contains("Path::new(SERVICE_PLIST).exists()"),
            "without the LaunchDaemon there is no service to refresh: {body}"
        );
        assert!(
            body.contains("service_refresh("),
            "the refresh must take its decision from service_refresh"
        );
    }

    #[test]
    fn service_refresh_keeps_a_newer_service_agent_and_replaces_the_rest() {
        let agent = Path::new("/Applications/hopssh.app/Contents/Resources/binaries/hop-agent");
        assert!(
            service_refresh(agent, Some("v0.11.40"), Some("v0.11.41")).is_none(),
            "the service has a newer agent: it stays"
        );
        assert!(
            service_refresh(agent, Some("v0.11.41"), Some("v0.11.40")).is_some(),
            "the app brings the newer agent: it replaces the service's"
        );
        assert!(
            service_refresh(agent, Some("v0.11.40"), Some("v0.11.40")).is_some(),
            "the same release is replaced, as convert_script does"
        );
        assert!(
            service_refresh(agent, None, Some("v0.11.40")).is_some(),
            "a version that cannot be read is replaced"
        );
        assert!(
            service_refresh(agent, Some("v0.11.40"), None).is_some(),
            "a service agent that cannot be read is replaced"
        );
    }

    #[test]
    fn service_refresh_is_one_admin_command_with_quoted_paths() {
        let agent = Path::new("/Applications/hopssh.app/Contents/Resources/binaries/hop-agent");
        assert_eq!(
            build_service_refresh_script(agent),
            r#"do shell script "cp '/Applications/hopssh.app/Contents/Resources/binaries/hop-agent' /usr/local/bin/hop-agent.new && codesign --force --sign - /usr/local/bin/hop-agent.new && mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent && launchctl kickstart -k system/com.hopssh.agent" with administrator privileges"#
        );
    }

    #[test]
    fn service_refresh_survives_an_apostrophe_in_the_path() {
        let agent = Path::new("/Users/Bob's Apps/hopssh.app/Contents/Resources/binaries/hop-agent");
        assert_eq!(
            build_service_refresh_script(agent),
            r#"do shell script "cp '/Users/Bob'\\''s Apps/hopssh.app/Contents/Resources/binaries/hop-agent' /usr/local/bin/hop-agent.new && codesign --force --sign - /usr/local/bin/hop-agent.new && mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent && launchctl kickstart -k system/com.hopssh.agent" with administrator privileges"#
        );
    }

    /// The step that replaces the service's agent, run for real against an
    /// agent that is still running, as the old service agent is while it is
    /// replaced. A `cp` over the running file (the control) leaves the new
    /// binary unable to start: the kernel keeps the old code signature for the
    /// file (the MBP incident of 2026-12-14). replace_agent_at must not.
    #[cfg(target_os = "macos")]
    #[test]
    fn replacing_a_running_agent_leaves_one_that_starts() {
        use std::process::Command;
        let dir = tempdir_lite();
        let sh = |cmd: &str| {
            let ok = Command::new("sh").arg("-c").arg(cmd).status().unwrap().success();
            assert!(ok, "{cmd}");
        };
        // Two different ad-hoc signed binaries: the old agent, the new one.
        let old = dir.join("old");
        let new = dir.join("new");
        sh(&format!("cp /bin/sleep {0} && codesign --force --sign - {0}", old.display()));
        sh(&format!("cp /bin/echo {0} && codesign --force --sign - {0}", new.display()));
        let starts = |dest: &std::path::Path, replace: &dyn Fn(&str)| -> bool {
            sh(&format!("cp {} {}", old.display(), dest.display()));
            let mut running = Command::new(dest).arg("30").spawn().unwrap();
            std::thread::sleep(std::time::Duration::from_millis(300));
            replace(&dest.display().to_string());
            let status = Command::new(dest).arg("hi").output().unwrap().status;
            let _ = running.kill();
            let _ = running.wait();
            status.success()
        };
        let control = dir.join("control");
        assert!(
            !starts(&control, &|d| sh(&format!("cp {} {d}", new.display()))),
            "control: a cp over the running agent must leave one that cannot start, or this test proves nothing"
        );
        let fixed = dir.join("fixed");
        assert!(
            starts(&fixed, &|d| sh(&replace_agent_at(&new.display().to_string(), d))),
            "the replaced agent must start"
        );
        assert!(!dir.join("fixed.new").exists(), "the .new file is renamed, not left behind");
    }

    #[test]
    fn service_replacement_never_copies_over_the_installed_agent() {
        let s = replace_service_agent("'/x/hop-agent'");
        assert_eq!(
            s,
            "cp '/x/hop-agent' /usr/local/bin/hop-agent.new && codesign --force --sign - /usr/local/bin/hop-agent.new && mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent"
        );
        for script in [
            build_service_refresh_script(Path::new("/x/hop-agent")),
            build_convert_script(Path::new("/x/hop-agent"), Path::new("/u"), true),
        ] {
            assert!(script.contains(&s), "both scripts replace the agent the same way: {script}");
        }
    }

    #[test]
    fn a_service_agent_that_cannot_run_is_repaired_at_launch() {
        assert!(service_needs_repair(Some("v0.11.38"), None), "the service's agent cannot run: repair");
        assert!(!service_needs_repair(Some("v0.11.38"), Some("v0.11.37")), "it runs: no prompt at launch");
        assert!(!service_needs_repair(Some("v0.11.38"), Some("v0.11.39")), "it runs: no prompt at launch");
        assert!(!service_needs_repair(None, None), "the app's agent cannot run either: a copy would not help");
        assert!(!service_needs_repair(None, Some("v0.11.37")), "nothing to repair");
    }

    #[test]
    fn the_app_repairs_the_background_service_at_launch() {
        let setup = function_source("pub fn run(");
        assert!(
            setup.contains("std::thread::spawn(repair_background_service)"),
            "setup must start the repair, off the main thread"
        );
        let body = function_source("fn repair_background_service(");
        for needle in ["Path::new(SERVICE_PLIST).exists()", "service_needs_repair(", "build_service_refresh_script("] {
            assert!(body.contains(needle), "repair_background_service must use {needle}");
        }
    }

    #[test]
    fn updater_key_is_compiled_in_only_when_updater_pub_exists() {
        let file = Path::new(env!("CARGO_MANIFEST_DIR")).join("updater.pub");
        assert_eq!(
            UPDATER_PUBKEY.is_some(),
            file.exists(),
            "the key is embedded when updater.pub is next to Cargo.toml, and not otherwise: without it in-app updates are off"
        );
    }

    #[test]
    fn compiled_updater_key_is_the_base64_of_a_minisign_public_key() {
        let Some(key) = UPDATER_PUBKEY else { return };
        // base64("untrusted comment:"), the first line of every minisign .pub file.
        assert!(
            key.starts_with("dW50cnVzdGVkIGNvbW1lbnQ6"),
            "the key must be the base64 of the whole .pub file, whose first line is \"untrusted comment:\""
        );
        assert!(
            !key.contains(char::is_whitespace),
            "base64 has no whitespace"
        );
    }

    #[test]
    fn build_script_embeds_the_key_only_from_a_successful_read() {
        let build = std::fs::read_to_string(Path::new(env!("CARGO_MANIFEST_DIR")).join("build.rs"))
            .expect("build.rs must exist");
        assert!(
            build.contains("cargo:rerun-if-changed=updater.pub"),
            "build.rs must watch updater.pub, also when it is absent, so that adding the file rebuilds"
        );
        let guard = build
            .find("if let Ok(")
            .expect("build.rs must emit the key only inside `if let Ok(..)`");
        let emit = build
            .find("cargo:rustc-env=HOPSSH_UPDATER_PUBKEY=")
            .expect("build.rs must set HOPSSH_UPDATER_PUBKEY");
        assert!(
            guard < emit,
            "the key must be emitted only after a successful read of updater.pub"
        );
    }

    #[test]
    fn updater_config_requires_signed_versions_and_names_no_feed() {
        let text =
            std::fs::read_to_string(Path::new(env!("CARGO_MANIFEST_DIR")).join("tauri.conf.json"))
                .expect("tauri.conf.json must exist");
        let conf: serde_json::Value =
            serde_json::from_str(&text).expect("tauri.conf.json must be JSON");
        let updater = &conf["plugins"]["updater"];
        assert_eq!(
            updater["requireSignedVersion"].as_bool(),
            Some(true),
            "a control plane must not offer a version other than the one that was signed"
        );
        assert_eq!(
            updater["pubkey"].as_str(),
            Some(""),
            "the key comes from updater.pub at build time, not from the config"
        );
        assert!(
            updater.get("endpoints").is_none(),
            "the endpoint is given at runtime, from the enrolled control plane"
        );
        assert!(
            !text.contains("releases.hopssh.com") && !text.contains("PLACEHOLDER"),
            "the old feed and the placeholder key must be gone"
        );
    }

    #[test]
    fn webview_is_not_granted_the_updater_plugin() {
        let caps = std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR"))
                .join("capabilities")
                .join("default.json"),
        )
        .expect("capabilities/default.json must exist");
        assert!(
            !caps.contains("\"updater:"),
            "the WebView reaches the updater through the desktop_update_* commands only"
        );
    }

    #[test]
    fn automatic_check_asks_the_enrolled_control_plane_through_rust() {
        let ts = frontend_source("updater.svelte.ts");
        let body = section(&ts, "export async function checkForUpdate()", "\n}\n");
        let gate = body
            .find("if (!agent.status) return;")
            .expect("the check must wait until the enrollment is known");
        let call = body
            .find("checkSignedUpdate()")
            .expect("checkForUpdate must ask through checkSignedUpdate");
        assert!(
            gate < call,
            "the enrollment gate (offset {gate}) must come before the call (offset {call})"
        );
        let ask = section(&ts, "async function askSignedUpdate()", "\n}\n");
        assert!(
            ask.contains("'desktop_update_check'") && ask.contains("updateEndpoint(agent.status)"),
            "the check must ask the enrolled control plane, through Rust"
        );
        assert!(
            !body.contains("HOSTED_CONTROL_PLANE") && !ask.contains("HOSTED_CONTROL_PLANE"),
            "the automatic check is not limited to hopssh.com: a self-hosted desktop checks its own control plane"
        );
        assert!(
            !ts.contains("pluginCheckAllowed"),
            "the hosted-only gate is gone"
        );
        assert!(
            !ts.contains("plugin-updater"),
            "the WebView must not import the updater plugin's JS API"
        );
        assert!(
            !ts.contains("downloadAndInstall") && !ts.contains("mod.check("),
            "no install or check goes through the plugin's JS API"
        );
    }

    #[test]
    fn pending_update_installs_through_rust() {
        let ts = frontend_source("updater.svelte.ts");
        let body = section(&ts, "export async function installPendingUpdate()", "\n}\n");
        assert!(
            body.contains("'desktop_update_install'"),
            "the banner's Install must call desktop_update_install"
        );
        assert!(
            !body.contains("downloadAndInstall"),
            "the banner must not install through the plugin's JS API"
        );
    }

    #[test]
    fn settings_install_takes_the_signed_update_before_the_installer_script() {
        let settings = frontend_source("Settings.svelte");
        let body = section(&settings, "async function installUpdateNow()", "\n  }\n");
        let check = body
            .find("checkSignedUpdate()")
            .expect("Install must ask for a signed update first");
        let install = body
            .find("'desktop_update_install'")
            .expect("Install must install a signed update");
        let signed = body.find("if (updateState.signed) {").expect(
            "an app that takes signed updates from this control plane must stop before the installer script",
        );
        let fallback = body.find("'install_update'").expect(
            "Install must keep the installer script for an app that takes no signed updates",
        );
        assert!(
            check < install && install < signed && signed < fallback,
            "the order must be the check, the signed install, the stop for a signed-only app, then the installer (offsets {check}, {install}, {signed}, {fallback})"
        );
        assert!(
            body[install..signed].contains("return;"),
            "the signed install must return before anything else runs"
        );
        // An attacker who can write the release could drop the .sig, or make
        // it unreadable: the installer script would then install a file nothing
        // signs. Such an app says why and offers the download page instead.
        assert!(
            body[signed..fallback].contains("return;"),
            "a signed-only app must never reach the installer script"
        );
        assert!(
            !body.contains("'desktop_update_check'"),
            "Install must use checkSignedUpdate, which keeps the banner and Settings on the same answer"
        );
    }

    #[test]
    fn signed_update_check_is_one_answer_for_banner_and_settings() {
        let updater = frontend_source("updater.svelte.ts");
        let body = section(&updater, "async function askSignedUpdate()", "\n}\n");
        assert!(body.contains("'desktop_update_check'"), "it asks Rust");
        assert!(
            body.contains("} catch"),
            "a refused check must not throw out of it"
        );
        for want in [
            "updateState.signed = check?.inApp ?? false",
            "updateState.inApp = version !== null",
            "pending = version ? { version } : null",
            "b.id !== -1",
        ] {
            assert!(
                body.contains(want),
                "checkSignedUpdate must record the answer: missing {want:?}"
            );
        }
        // Whether the app takes only signed updates is the check's inApp and
        // nothing else: set to false on an error, Install would run the
        // installer script again.
        let mut sets = Vec::new();
        let mut dirs = vec![Path::new(env!("CARGO_MANIFEST_DIR")).join("../src")];
        while let Some(dir) = dirs.pop() {
            for entry in std::fs::read_dir(&dir).expect("the frontend's sources") {
                let path = entry.expect("a frontend file").path();
                if path.is_dir() {
                    dirs.push(path);
                } else if path.extension().is_some_and(|e| e == "ts" || e == "svelte") {
                    let src = std::fs::read_to_string(&path).expect("a frontend file");
                    let compact: String = src.split_whitespace().collect();
                    for (i, _) in compact.match_indices("updateState.signed=") {
                        let rest = &compact[i..];
                        sets.push(rest[..rest.find(';').unwrap_or(rest.len())].to_string());
                    }
                }
            }
        }
        assert_eq!(
            sets,
            ["updateState.signed=check?.inApp??false"],
            "updateState.signed must be set once, from the check's inApp"
        );
        for (name, head) in [
            ("the launch check", "export async function checkForUpdate()"),
            ("Check for updates", "export async function manualCheck()"),
        ] {
            let caller = section(&updater, head, "\n}\n");
            assert!(
                caller.contains("checkSignedUpdate()")
                    && !caller.contains("'desktop_update_check'"),
                "{name} must ask through checkSignedUpdate"
            );
        }
    }

    #[test]
    fn desktop_update_check_answers_a_failure_on_the_signed_path() {
        let body = function_source("async fn desktop_update_check(");
        let address = body
            .find("in_app_update_url(")
            .expect("desktop_update_check must build the address");
        let signed = &body[address..];
        let signed = &signed[signed.find("};").expect("the else of the address")..];
        assert!(
            !signed.contains(")?") && !signed.contains("map_err"),
            "past the address a failure must be an answer (error), not Err: Settings would not know the app takes only signed updates"
        );
        assert!(
            signed.contains("error: Some("),
            "a failed check must say why"
        );
    }

    #[test]
    fn banner_install_keeps_the_banner_and_says_why_when_it_fails() {
        let banner = frontend_source("BannerStrip.svelte");
        let body = section(&banner, "async function applyUpdate(", "\n  }\n");
        assert!(
            body.contains("} catch"),
            "a failed install must not be silent"
        );
        let finally = body.find("} finally").map_or("", |i| &body[i..]);
        assert!(
            !finally.contains("dismissBanner"),
            "the banner must stay when the install failed"
        );
    }

    /// The re-checks while the app keeps running are measured in wall-clock
    /// time, go through the launch check's path, and never install on their own:
    /// the install is a click (the banner's or Settings').
    #[test]
    fn periodic_update_check_reads_the_clock_and_never_installs() {
        let updater = frontend_source("updater.svelte.ts");
        let start = section(
            &updater,
            "export function startPeriodicUpdateCheck()",
            "\n}\n",
        );
        assert!(
            start.contains("UPDATE_CHECK_TICK_MS") && !start.contains("UPDATE_CHECK_INTERVAL_MS"),
            "the timer is the short tick: a six-hour timer does not count the hours a Mac sleeps"
        );
        let look = section(&updater, "export async function checkForUpdate()", "\n}\n");
        assert!(
            look.contains("checkDue(lastCheckAt, Date.now())"),
            "a look at the clock checks only when six hours of wall clock have passed"
        );
        assert_eq!(
            updater.matches("'desktop_update_install'").count(),
            1,
            "only installPendingUpdate installs, and only the banner's and Settings' clicks call it"
        );
        let app = std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR"))
                .join("..")
                .join("src")
                .join("App.svelte"),
        )
        .expect("App.svelte must be readable");
        assert!(
            app.contains("startPeriodicUpdateCheck();") && app.contains("stopPeriodicUpdateCheck();"),
            "App.svelte starts the re-checks on mount and stops them on destroy"
        );
        assert!(
            !app.contains("installPendingUpdate"),
            "App.svelte never installs"
        );
    }

    /// A banner dismissed for a version stays down for that version. Every
    /// check (launch, re-checks, Settings) is one function with one answer, and
    /// at most one runs at a time.
    #[test]
    fn dismissed_update_banner_stays_down_for_its_version() {
        let updater = frontend_source("updater.svelte.ts");
        let dismiss = section(&updater, "export function dismissUpdateBanner()", "\n}\n");
        assert!(
            dismiss.contains("dismissedVersion = pending?.version ?? null"),
            "the dismissal records the version the banner offered"
        );
        let ask = section(&updater, "async function askSignedUpdate()", "\n}\n");
        assert!(
            ask.contains("shouldShowUpdateBanner(version, dismissedVersion)")
                && ask.contains("checkStamp("),
            "every clean answer decides the banner by the dismissal, and stamps the check time"
        );
        let check = section(&updater, "export function checkSignedUpdate()", "\n}\n");
        assert!(check.contains("inFlight"), "at most one check runs at a time");
        let strip = frontend_source("BannerStrip.svelte");
        assert!(
            strip.contains("dismissUpdateBanner()"),
            "dismissing the updater's banner must record its version"
        );
    }

    /// The signed check has a time limit of its own. The plugin's download
    /// after it is not capped: a timeout on the builder would cap that too.
    #[test]
    fn signed_update_check_has_a_time_limit() {
        let body = function_source("async fn check_signed_update(");
        assert!(
            body.contains("tokio::time::timeout(SIGNED_CHECK_LIMIT, updater.check())"),
            "the check must be bounded, or a stalled request holds every caller forever"
        );
        assert!(
            !body.contains(".timeout("),
            "the limit must not be set on the updater builder: the download would be capped too"
        );
    }

    /// A failed check is an answer that keeps the offer. Rust clears the stored
    /// update only on a clean answer, and the WebView's failed check keeps the
    /// banner and its pending version.
    #[test]
    fn failed_update_check_keeps_the_offer_it_failed_to_renew() {
        let body = function_source("async fn desktop_update_check(");
        let err = body
            .find("Err(e) =>")
            .expect("a failed check must be an answer");
        assert!(
            !body[err..].contains("update.lock()"),
            "the failure arm must not clear the stored update: Install would say none is waiting"
        );
        // The arm alone is not enough: a clear can also sit earlier in the
        // function, where this scan never looks. The only clear allowed is the
        // one for an address this app does not take signed updates from (the
        // else of in_app_update_url); past it, only the clean answer may write.
        let clean = body
            .find("Ok(update) =>")
            .expect("a clean answer must write the stored update");
        let signed = &body[body.find("in_app_update_url(").expect("the address")..];
        let past_address = &signed[signed.find("else {").expect("the else of the address")..];
        // The else's own clear is the one allowed clear; it sits before the
        // closing brace of the let-else.
        let past_address = &past_address[past_address.find("};").expect("the end of the else")..];
        let clean = body
            .find("Ok(update) =>")
            .expect("a clean answer must write the stored update");
        let writes = body
            .match_indices("update.lock() =")
            .map(|(i, _)| i)
            .collect::<Vec<_>>();
        assert_eq!(
            writes.len(),
            2,
            "only two places may write the stored update: the no-signed-path clear and the clean answer"
        );
        assert!(
            body.find("else {").expect("the else of the address") < writes[0],
            "the first write must come after the else opens: the clear inside it (no signed path)"
        );
        assert!(
            writes[1] > clean,
            "the second write must be inside the clean answer (offset {} is before it)",
            writes[1]
        );
        let updater = frontend_source("updater.svelte.ts");
        let ask = section(&updater, "async function askSignedUpdate()", "\n}\n");
        let failed = ask
            .find("check.error !== null")
            .expect("a failed check must be recognised");
        let offer = ask.find("pending = version").expect("a clean answer sets the offer");
        let banner = ask
            .find("agent.banners = agent.banners.filter")
            .expect("a clean answer sets the banner");
        assert!(
            failed < offer && failed < banner,
            "the failure branch must return before the offer and the banner change (offsets {failed}, {offer}, {banner})"
        );
        assert!(
            ask[failed..offer].contains("return null;"),
            "the failure branch must return"
        );
    }
}
