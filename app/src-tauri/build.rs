fn main() {
    // The iOS player is Swift compiled into the app by Xcode (Player.swift),
    // which the static library is linked against there. The dynamic library
    // cargo also builds has nothing to resolve those names with, so it is told
    // to leave them open.
    if std::env::var("CARGO_CFG_TARGET_OS").as_deref() == Ok("ios") {
        for f in ["init", "load", "play", "pause", "seek", "loop", "release"] {
            println!("cargo:rustc-cdylib-link-arg=-Wl,-U,_pc_player_{f}");
        }
    }
    tauri_build::build()
}
