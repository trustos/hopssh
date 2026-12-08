use base64::Engine;

fn main() {
    // updater.pub, next to Cargo.toml, is the desktop updater's public key. Its
    // base64 goes into the binary as HOPSSH_UPDATER_PUBKEY. Without the file the
    // variable is not set and in-app updates are off. Watched even when absent,
    // so that adding the file rebuilds.
    println!("cargo:rerun-if-changed=updater.pub");
    let manifest = std::env::var("CARGO_MANIFEST_DIR").expect("cargo sets CARGO_MANIFEST_DIR");
    if let Ok(bytes) = std::fs::read(std::path::Path::new(&manifest).join("updater.pub")) {
        let encoded = base64::engine::general_purpose::STANDARD.encode(bytes);
        println!("cargo:rustc-env=HOPSSH_UPDATER_PUBKEY={encoded}");
    }
    tauri_build::build()
}
