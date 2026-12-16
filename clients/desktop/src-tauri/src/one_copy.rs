//! macOS: one copy of the app per user.
//!
//! After a restart two things open hopssh: macOS, which brings back the apps
//! that were open, and our LaunchAgent ("Open hopssh on login"). launchd runs
//! the program itself, so macOS does not see that the app is running already.
//! Two menu bar icons were the result.
//!
//! The copy that runs holds a lock on a file in the user's own folder. The
//! system lets go of it when the process ends, however it ends, so a crash
//! leaves nothing behind. tauri-plugin-single-instance, which Windows and Linux
//! use, has a socket in /tmp here: another user of the Mac can hold its name,
//! and two copies that start at the same time both pass.

use std::ffi::OsStr;
use std::fs::File;
use std::io::{Read, Seek, Write};
use std::os::fd::AsRawFd;
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};

use parking_lot::Mutex;

/// The lock of this process, while it has it.
static LOCK: Mutex<Option<Lock>> = Mutex::new(None);

/// The locked file.
#[derive(Debug)]
struct Lock(File);

impl Drop for Lock {
    // Closing the file is not enough: a program that is being started has a
    // copy of it for a moment, and the lock would stay until that is closed.
    fn drop(&mut self) {
        unsafe { libc::flock(self.0.as_raw_fd(), libc::LOCK_UN) };
    }
}

#[derive(Debug)]
enum Claim {
    /// No other copy runs. The lock is ours until it is dropped.
    Ours(Lock),
    /// Another copy runs, from this path (empty if it has not said yet).
    Taken(PathBuf),
}

/// Takes the lock at `path`, and leaves `app` in it for a later copy to find.
fn claim(path: &Path, app: &Path) -> std::io::Result<Claim> {
    if let Some(dir) = path.parent() {
        std::fs::create_dir_all(dir)?;
    }
    // Not truncated here: until the lock is ours the content is another's.
    let mut file = File::options()
        .read(true)
        .write(true)
        .create(true)
        .truncate(false)
        .open(path)?;
    // Rust opens files close-on-exec, so the agent we start does not keep it.
    if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) } != 0 {
        let e = std::io::Error::last_os_error();
        if e.kind() != std::io::ErrorKind::WouldBlock {
            return Err(e);
        }
        let mut other = Vec::new();
        file.read_to_end(&mut other)?;
        return Ok(Claim::Taken(PathBuf::from(OsStr::from_bytes(&other))));
    }
    file.set_len(0)?;
    file.rewind()?;
    file.write_all(app.as_os_str().as_bytes())?;
    Ok(Claim::Ours(Lock(file)))
}

/// The .app that holds the program `exe`, or None for a bare binary.
fn bundle_of(exe: &Path) -> Option<&Path> {
    exe.ancestors()
        .find(|p| p.extension().is_some_and(|e| e == "app"))
}

/// Whether this process may go on. False: another copy runs, and this one must
/// end before it starts an agent or shows an icon. If someone opened it (not
/// the login start), the running copy shows its window.
pub fn may_run(lock: Option<PathBuf>, login_start: bool) -> bool {
    let exe = std::env::current_exe().unwrap_or_default();
    let app = bundle_of(&exe).unwrap_or(Path::new(""));
    let Some(lock) = lock else { return true };
    match claim(&lock, app) {
        Ok(Claim::Ours(held)) => {
            *LOCK.lock() = Some(held);
            true
        }
        Ok(Claim::Taken(running)) => {
            log::info!("hopssh is running already; this copy ends");
            if !login_start && !running.as_os_str().is_empty() {
                // macOS tells the running app, as it does for a click in the
                // Dock (RunEvent::Reopen). Should macOS not know it yet and
                // start a copy instead, the argument ends that one quietly
                // and not with another `open`.
                let _ = std::process::Command::new("/usr/bin/open")
                    .arg(&running)
                    .args(["--args", "--start-minimized"])
                    .spawn();
            }
            false
        }
        // Two copies are better than none.
        Err(e) => {
            log::warn!("could not check for another copy ({}): {e}", lock.display());
            true
        }
    }
}

/// Lets the next copy start while this one is still ending: the update opens
/// the new app before the old process is gone.
pub fn release() {
    LOCK.lock().take();
}

#[cfg(test)]
mod tests {
    use super::*;

    fn lock_path(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("hopssh-one-copy-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        dir.join("hopssh/desktop.lock")
    }

    #[test]
    fn the_second_copy_finds_the_first() {
        let path = lock_path("second");
        let first = claim(&path, Path::new("/Applications/hopssh.app")).unwrap();
        assert!(matches!(first, Claim::Ours(_)), "{first:?}");
        for _ in 0..2 {
            match claim(&path, Path::new("/Volumes/hopssh/hopssh.app")).unwrap() {
                Claim::Taken(p) => assert_eq!(p, Path::new("/Applications/hopssh.app")),
                c => panic!("a second copy got the lock: {c:?}"),
            }
        }
        // The first one ends, in whatever way; its file stays.
        drop(first);
        assert!(path.exists());
        let next = claim(&path, Path::new("/a.app")).unwrap();
        assert!(matches!(next, Claim::Ours(_)), "{next:?}");
        match claim(&path, Path::new("/b.app")).unwrap() {
            Claim::Taken(p) => assert_eq!(p, Path::new("/a.app"), "the old path must be gone"),
            c => panic!("{c:?}"),
        }
    }

    /// A program that is being started has a copy of the open file until it
    /// runs. An update must not wait for it: the new app would end.
    #[test]
    fn a_program_being_started_does_not_keep_the_lock() {
        let path = lock_path("child");
        let Claim::Ours(lock) = claim(&path, Path::new("/a.app")).unwrap() else {
            panic!("the lock must be free");
        };
        let _in_the_child = lock.0.try_clone().unwrap();
        drop(lock);
        let next = claim(&path, Path::new("/a.app")).unwrap();
        assert!(matches!(next, Claim::Ours(_)), "{next:?}");
    }

    #[test]
    fn of_copies_that_start_together_one_stays() {
        let path = lock_path("together");
        let start = std::sync::Barrier::new(8);
        let claims: Vec<Claim> = std::thread::scope(|s| {
            let copies: Vec<_> = (0..8)
                .map(|_| {
                    s.spawn(|| {
                        start.wait();
                        claim(&path, Path::new("/a.app")).unwrap()
                    })
                })
                .collect();
            copies.into_iter().map(|c| c.join().unwrap()).collect()
        });
        let ours = claims.iter().filter(|c| matches!(c, Claim::Ours(_))).count();
        assert_eq!(ours, 1, "{claims:?}");
    }

    #[test]
    fn without_a_lock_file_the_app_still_starts() {
        assert!(may_run(None, true));
        assert!(may_run(Some(PathBuf::from("/dev/null/no/desktop.lock")), true));
    }

    #[test]
    fn release_lets_the_next_copy_in() {
        let path = lock_path("release");
        assert!(may_run(Some(path.clone()), true));
        assert!(!may_run(Some(path.clone()), true));
        release();
        assert!(may_run(Some(path), true));
        release();
    }

    #[test]
    fn the_bundle_of_a_program() {
        let exe = Path::new("/Applications/hopssh.app/Contents/MacOS/hopssh-desktop");
        assert_eq!(bundle_of(exe), Some(Path::new("/Applications/hopssh.app")));
        assert_eq!(bundle_of(Path::new("/usr/bin/hopssh-desktop")), None);
    }
}
