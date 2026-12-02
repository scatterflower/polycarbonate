import AVFoundation
import MediaPlayer
import UIKit

// The phone's own player: AVQueuePlayer with the system's audio session, Now
// Playing information and remote commands (lock screen, Control Centre,
// headphones, CarPlay). The page decides what plays (the queue lives there)
// and this plays it.
//
// The page drives two "decks", as it does everywhere else: the one sounding
// and the one holding the next track. Here they are the player's current item
// and the item queued after it, so the change from one to the next is made by
// the player itself, without waiting for the page (which iOS may have put to
// sleep in the background).
//
// Rust calls the pc_player_* functions at the bottom (ios_player.rs) and is
// handed events as JSON: {deck, kind, pos, dur, msg, action}. The kinds are
// the ones the desktop engine sends (time, playing, waiting, ended, error)
// plus play and pause for changes the page did not ask for, and remote for
// next / previous pressed outside the app.

typealias PlayerEventFn = @convention(c) (UnsafePointer<CChar>) -> Void

final class PhonePlayer: NSObject {
  static let shared = PhonePlayer()

  var send: PlayerEventFn?
  private let player = AVQueuePlayer()
  private var items: [AVPlayerItem?] = [nil, nil]
  private var metas: [[String: Any]] = [[:], [:]]
  private var art: [UIImage?] = [nil, nil]
  private var current = -1
  private var want = false
  private var looping = false
  private var ready = false
  private var watching: [NSKeyValueObservation] = []
  private var itemWatch: [NSKeyValueObservation?] = [nil, nil]

  private func setUp() {
    if ready { return }
    ready = true
    player.automaticallyWaitsToMinimizeStalling = true
    // (Scripted tests must never make a sound.)
    if ProcessInfo.processInfo.environment["POLYCARBONATE_MUTE"] != nil { player.isMuted = true }
    try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .default)

    player.addPeriodicTimeObserver(forInterval: CMTime(value: 1, timescale: 2), queue: .main) { [weak self] _ in
      guard let s = self, s.current >= 0, s.player.timeControlStatus == .playing else { return }
      s.emit("time")
    }
    watching.append(player.observe(\.timeControlStatus) { [weak self] p, _ in
      DispatchQueue.main.async {
        guard let s = self, s.current >= 0 else { return }
        switch p.timeControlStatus {
        case .playing: s.emit("time"); s.emit("playing"); s.nowPlaying()
        case .waitingToPlayAtSpecifiedRate: if s.want { s.emit("waiting") }
        default: break
        }
      }
    })
    watching.append(player.observe(\.currentItem) { [weak self] _, _ in
      DispatchQueue.main.async { self?.itemChanged() }
    })

    let nc = NotificationCenter.default
    nc.addObserver(self, selector: #selector(itemEnded(_:)), name: .AVPlayerItemDidPlayToEndTime, object: nil)
    nc.addObserver(self, selector: #selector(itemFailed(_:)), name: .AVPlayerItemFailedToPlayToEndTime, object: nil)
    nc.addObserver(self, selector: #selector(interrupted(_:)), name: AVAudioSession.interruptionNotification, object: nil)
    nc.addObserver(self, selector: #selector(routeChanged(_:)), name: AVAudioSession.routeChangeNotification, object: nil)

    let rc = MPRemoteCommandCenter.shared()
    rc.playCommand.addTarget { [weak self] _ in self?.outside(play: true) ?? .commandFailed }
    rc.pauseCommand.addTarget { [weak self] _ in self?.outside(play: false) ?? .commandFailed }
    rc.togglePlayPauseCommand.addTarget { [weak self] _ in
      guard let s = self else { return .commandFailed }
      return s.outside(play: !s.want)
    }
    rc.nextTrackCommand.addTarget { [weak self] _ in self?.remote("next"); return .success }
    rc.previousTrackCommand.addTarget { [weak self] _ in self?.remote("previous"); return .success }
    rc.changePlaybackPositionCommand.addTarget { [weak self] ev in
      guard let s = self, s.current >= 0, let e = ev as? MPChangePlaybackPositionCommandEvent else { return .commandFailed }
      s.seek(s.current, e.positionTime)
      return .success
    }
  }

  // MARK: commands from the page

  func load(_ deck: Int, _ url: String, _ meta: [String: Any]) {
    setUp()
    guard deck == 0 || deck == 1 else { return }
    let other = 1 - deck
    if url.isEmpty {
      if deck == current {
        player.pause()
        player.removeAllItems()
        forget(0); forget(1)
        current = -1
        want = false
        MPNowPlayingInfoCenter.default().nowPlayingInfo = nil
      } else if let it = items[deck] {
        player.remove(it)
        forget(deck)
      }
      return
    }
    guard let u = URL(string: url) else { emit("error", deck: deck, msg: "Could not play this track."); return }
    // (The page lines the next track up again whenever its plan changes; the
    // same address twice is the same track.)
    if deck != current, let it = items[deck], (it.asset as? AVURLAsset)?.url == u { return }
    let item = AVPlayerItem(url: u)
    if current < 0 || current == deck {
      player.removeAllItems()
      forget(other)
      remember(deck, item, meta)
      current = deck
      setLoop(false)
      player.insert(item, after: nil)
      nowPlaying()
    } else {
      if let old = items[deck] { player.remove(old) }
      remember(deck, item, meta)
      if player.canInsert(item, after: player.currentItem) { player.insert(item, after: player.currentItem) }
    }
  }

  func play(_ deck: Int) {
    setUp()
    if deck != current {
      // The page skipped to the track it had lined up.
      guard deck == 0 || deck == 1, items[deck] != nil, current >= 0 else { return }
      let old = current
      current = deck
      setLoop(false)
      player.advanceToNextItem()
      forget(old)
    }
    want = true
    try? AVAudioSession.sharedInstance().setActive(true)
    player.play()
    nowPlaying()
  }

  func pause(_ deck: Int) {
    guard deck == current else { return }
    want = false
    player.pause()
    nowPlaying()
  }

  func seek(_ deck: Int, _ secs: Double) {
    guard deck == current else { return }
    player.seek(to: CMTime(seconds: max(0, secs), preferredTimescale: 1000), toleranceBefore: .zero, toleranceAfter: .zero) { [weak self] _ in
      DispatchQueue.main.async { self?.emit("time"); self?.nowPlaying() }
    }
  }

  func loop(_ deck: Int, _ on: Bool) {
    if deck == current { setLoop(on) }
  }

  func release() {
    player.pause()
    player.removeAllItems()
    forget(0); forget(1)
    current = -1
    want = false
    MPNowPlayingInfoCenter.default().nowPlayingInfo = nil
    try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
  }

  // MARK: what the player and the system report

  private func setLoop(_ on: Bool) {
    looping = on
    player.actionAtItemEnd = on ? .none : .advance
  }

  private func remember(_ deck: Int, _ item: AVPlayerItem, _ meta: [String: Any]) {
    items[deck] = item
    metas[deck] = meta
    art[deck] = nil
    itemWatch[deck] = item.observe(\.status) { [weak self] it, _ in
      DispatchQueue.main.async {
        guard let s = self, s.items[deck] === it, it.status == .failed else { return }
        s.emit("error", deck: deck, msg: "Could not play this track" + (it.error.map { " (\($0.localizedDescription))" } ?? "") + ".")
      }
    }
    if let a = meta["art"] as? String, let u = URL(string: a) {
      URLSession.shared.dataTask(with: u) { [weak self] data, _, _ in
        guard let data = data, let img = UIImage(data: data) else { return }
        DispatchQueue.main.async {
          guard let s = self, s.items[deck] === item else { return }
          s.art[deck] = img
          if s.current == deck { s.nowPlaying() }
        }
      }.resume()
    }
  }

  private func forget(_ deck: Int) {
    items[deck] = nil
    itemWatch[deck] = nil
    metas[deck] = [:]
    art[deck] = nil
  }

  @objc private func itemEnded(_ n: Notification) {
    guard let it = n.object as? AVPlayerItem, current >= 0, items[current] === it else { return }
    if looping {
      player.seek(to: .zero)
      player.play()
      return
    }
    let old = current, next = 1 - current
    emit("ended", deck: old)
    forget(old)
    if items[next] != nil {
      // The player is already moving on to the track lined up after it.
      current = next
      nowPlaying()
    } else {
      current = -1
      want = false
    }
  }

  private func itemChanged() {
    // (Covers a change of item that came without an end-of-item notice.)
    guard let it = player.currentItem, current >= 0, items[current] !== it else { return }
    let next = 1 - current
    if items[next] === it {
      emit("ended", deck: current)
      forget(current)
      current = next
      nowPlaying()
    }
  }

  @objc private func itemFailed(_ n: Notification) {
    guard let it = n.object as? AVPlayerItem, current >= 0, items[current] === it else { return }
    emit("error", msg: "The stream stopped.")
  }

  @objc private func interrupted(_ n: Notification) {
    guard let raw = n.userInfo?[AVAudioSessionInterruptionTypeKey] as? UInt, let kind = AVAudioSession.InterruptionType(rawValue: raw), current >= 0 else { return }
    if kind == .began {
      if want { want = false; emit("pause"); nowPlaying() }
    } else if let o = n.userInfo?[AVAudioSessionInterruptionOptionKey] as? UInt, AVAudioSession.InterruptionOptions(rawValue: o).contains(.shouldResume) {
      _ = outside(play: true)
    }
  }

  @objc private func routeChanged(_ n: Notification) {
    // Headphones pulled out, a speaker switched off: stop, as every player does.
    guard let raw = n.userInfo?[AVAudioSessionRouteChangeReasonKey] as? UInt, AVAudioSession.RouteChangeReason(rawValue: raw) == .oldDeviceUnavailable else { return }
    DispatchQueue.main.async { if self.want { _ = self.outside(play: false) } }
  }

  /// Play or pause asked for outside the app: done here, and the page is told.
  private func outside(play: Bool) -> MPRemoteCommandHandlerStatus {
    guard current >= 0 else { return .noSuchContent }
    want = play
    if play {
      try? AVAudioSession.sharedInstance().setActive(true)
      player.play()
    } else {
      player.pause()
    }
    emit(play ? "play" : "pause")
    nowPlaying()
    return .success
  }

  private func remote(_ action: String) {
    emitJSON(["deck": max(current, 0), "kind": "remote", "action": action])
  }

  private func nowPlaying() {
    guard current >= 0, let item = items[current] else { return }
    let m = metas[current]
    var info: [String: Any] = [
      MPMediaItemPropertyTitle: m["title"] as? String ?? "",
      MPMediaItemPropertyArtist: m["artist"] as? String ?? "",
      MPMediaItemPropertyAlbumTitle: m["album"] as? String ?? "",
      MPNowPlayingInfoPropertyElapsedPlaybackTime: max(0, player.currentTime().seconds.isFinite ? player.currentTime().seconds : 0),
      MPNowPlayingInfoPropertyPlaybackRate: want ? 1.0 : 0.0,
    ]
    let d = item.duration.seconds
    if d.isFinite, d > 0 { info[MPMediaItemPropertyPlaybackDuration] = d } else if let md = m["duration"] as? Double, md > 0 { info[MPMediaItemPropertyPlaybackDuration] = md }
    if let img = art[current] { info[MPMediaItemPropertyArtwork] = MPMediaItemArtwork(boundsSize: img.size) { _ in img } }
    MPNowPlayingInfoCenter.default().nowPlayingInfo = info
  }

  private func emit(_ kind: String, deck: Int? = nil, msg: String? = nil) {
    let d = deck ?? current
    guard d >= 0 else { return }
    var e: [String: Any] = ["deck": d, "kind": kind]
    if kind == "time", d == current {
      let t = player.currentTime().seconds
      e["pos"] = t.isFinite ? max(0, t) : 0
      if let dur = items[d]?.duration.seconds, dur.isFinite, dur > 0 { e["dur"] = dur }
    }
    if let msg = msg { e["msg"] = msg }
    emitJSON(e)
  }

  private func emitJSON(_ e: [String: Any]) {
    guard let send = send, let data = try? JSONSerialization.data(withJSONObject: e), let s = String(data: data, encoding: .utf8) else { return }
    s.withCString { send($0) }
  }
}

private func onMain(_ f: @escaping () -> Void) {
  if Thread.isMainThread { f() } else { DispatchQueue.main.async(execute: f) }
}

@_cdecl("pc_player_init")
public func pcPlayerInit(_ send: @escaping @convention(c) (UnsafePointer<CChar>) -> Void) {
  onMain { PhonePlayer.shared.send = send }
}

@_cdecl("pc_player_load")
public func pcPlayerLoad(_ deck: Int32, _ url: UnsafePointer<CChar>, _ meta: UnsafePointer<CChar>) {
  let u = String(cString: url)
  let m = (try? JSONSerialization.jsonObject(with: Data(String(cString: meta).utf8))) as? [String: Any] ?? [:]
  onMain { PhonePlayer.shared.load(Int(deck), u, m) }
}

@_cdecl("pc_player_play")
public func pcPlayerPlay(_ deck: Int32) { onMain { PhonePlayer.shared.play(Int(deck)) } }

@_cdecl("pc_player_pause")
public func pcPlayerPause(_ deck: Int32) { onMain { PhonePlayer.shared.pause(Int(deck)) } }

@_cdecl("pc_player_seek")
public func pcPlayerSeek(_ deck: Int32, _ secs: Double) { onMain { PhonePlayer.shared.seek(Int(deck), secs) } }

@_cdecl("pc_player_loop")
public func pcPlayerLoop(_ deck: Int32, _ on: Bool) { onMain { PhonePlayer.shared.loop(Int(deck), on) } }

@_cdecl("pc_player_release")
public func pcPlayerRelease() { onMain { PhonePlayer.shared.release() } }
