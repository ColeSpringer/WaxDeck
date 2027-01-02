# Connect and casting

Every signed-in WaxDeck client is both a remote control and a
controllable player. The device picker on the player screen (the cast
icon) lists everywhere your audio can go: your other signed-in
devices, Chromecast devices and speaker groups, DLNA renderers, and
the server's own audio output when the jukebox is enabled.

## Playing on another device

Tap the cast icon on the player screen and pick a target. If you were
already listening, playback moves there and keeps your position; the
same picker later moves it back, or anywhere else, mid-track. What a
shared speaker plays is visible to everyone in the household, and
anyone whose account has **Shared outputs** can send audio to it, pause,
seek, or change its volume from their own device; your own phones and
laptops are visible only to you.

The picker also lists sessions already playing elsewhere. Tapping one
opens a remote control with live position, play and pause, seek,
skip, volume where the device supports it, and a "Transfer here" button
that pulls the audio onto the device in your hand.

A few rules follow from "a device plays one thing":

- Sending your audio somewhere else is a handoff, not a copy. The whole
  queue goes - the running order, where you are in it, the speed, repeat
  and shuffle - the target picks it up where you left off, and the
  device you sent it from goes quiet. A speaker plays at normal speed,
  whatever you were listening at.
- What the target was playing ends there, its place kept. If a speaker
  then refuses the queue you sent, it goes quiet too, rather than playing
  on with nothing left to control it.
- A remote control reaches the session it is showing and nothing else.
  A device that has moved on since the list was drawn ignores what
  arrives for a session it is no longer playing, rather than pausing
  whatever it happens to be playing now.
- Live radio stays on the device that tuned it. A station is a stream
  rather than a queue, so there is nothing to hand over; the picker
  says so while one is playing, and sessions on your other devices stay
  controllable from there. Sending something to a device that is
  playing a station still works - the station stops and the queue
  starts.
- A speed change from another device is your own. Set on a show or a
  book it is remembered like any other, so the next episode plays at
  it; set on a track it lasts as long as a local one does, which is
  until the next track.

A speaker keeps your places the way the app does. Skipping to an
episode, a book or a track of 30 minutes or more starts it where you
left it, and so does the speaker moving on to one by itself or by its
own Next button. Skipping away from one keeps where you were: always for
a book, and for an episode or a long track once you have heard 30
seconds of it. Before that it goes back to the place it had, so stepping
through a queue loses nothing. A shorter track keeps no place when you
skip it. An episode or a book that plays to its end is finished.
Pausing, stopping or moving the audio to another device keeps the place
as it is, and so does stopping at the speaker, by voice or from another
app: play after that carries on from there. What another app starts on
the speaker is never taken for your own listening, and Play on a
renderer's own remote carries on from your place too, where the renderer
says what it plays. What you finish on another device meanwhile stays
finished, whatever the speaker was paused on.

Audiobooks play on a Chromecast, a renderer, and the jukebox like
anything else, including the ones held as several files. The device is
handed the files and steps through them, so a chapter boundary that
falls on one of them has the device's own gap at it, and jumping to a
chapter in another file takes a moment to load; where you are is the
place in the book throughout, and it is what a resume anywhere picks up.

## Transitions on speakers and in browsers

What the three music transitions and the two for podcasts and books do
is in [Getting started](getting-started.md#between-one-item-and-the-next).
Speakers and browsers get Gapless and Crossfade from a queue the server
renders as one continuous stream with sample-exact seams, which needs
the streaming engine. One older than the server may take no fade for
each track, and joins them all.

A Chromecast plays such a rendering under Gapless or Crossfade, when
the queue is all music. Under Standard it plays item by item, with the
speaker's own break between items, and so does any queue holding a
podcast or a book. DLNA renderers and the jukebox always play item by
item. A rendering fades as the apps do: neighbours on one album are
joined, and a short track shortens only the fades beside it. The server
renders a cast queue again whenever you edit it, from the choice stored
on the session owner's account, so a choice made while a speaker plays
is heard once the queue is edited or sent again. A skip to a track that
fades in, or back to its start, takes a moment to load: the speaker is
sent a stream that begins there, so nothing of the track before it is
heard. So does turning on repeat one, which leaves the speaker holding
that track alone.

Item by item, a Chromecast is sent the file itself where it can decode
it, and a converted stream where it cannot, which takes a transcode
slot: ALAC, AIFF, WMA, WavPack and Monkey's Audio files, anything above
96 kHz, tracks carved out of a larger file, tracks given a start and an
end of their own, and speech with voice boost
on. With no streaming engine to convert them, those files and carved
tracks are refused where you start one, saying why, and a queue passes
over them. A track given a start and an end is then sent whole: it starts
where it should and its clock is right, but the speaker plays on to the
end of the file, the clock standing at the track's end.

A browser renders the run of music ahead in the queue the same way. A
podcast or a book ends that run and plays on its own. Editing the queue
rarely interrupts what is playing: a replacement is rendered behind it
and swapped in at the next seam. Choosing another music transition does
interrupt it, for a moment, unless nothing ahead would pass otherwise:
the track goes on where it stood, in a stream that ends the new way, or
the next one does where this one is about to end. So does an edit under
Crossfade that changes how the track playing fades out, such as putting
the next track of its album after it. A track that was to join the next
one plays on as it is, so a song put after it starts as it ends, without
the fade the apps give the two. A track on repeat one, and under
Crossfade one with nothing left to fade into, moves to a stream of its
own three seconds before the next would be heard, which is a short
break, and plays to its end. Without the streaming engine, or when the
browser cannot play what it renders, a browser leaves the shortest gap
it can and fades nothing, and Settings says so under the choice. The
parts of a book join in a browser too, except where the stream is
converted as it plays (voice boost, or a quality cap), which cannot be
fetched ahead.

A rendering counts against the server's transcode limits, as one slot
per listener. When the server is full the browser says so rather than
quietly playing with gaps.

**Level the volume**, under Settings, Playback, Casting, plays a
rendered queue at one loudness. It is on your account too. It reads the
measurements the analyze pass stores per file, so a library that has
never been analyzed plays unlevelled whatever this says; run the
analyze pass first if you want it. One level applies to the whole queue,
because there is no seam in a rendered stream at which it could change.
On a server without the streaming engine it shows disabled, with a line
saying why; while the engine is unreachable it stays live, and applies
once it answers.

## Casting setup

Cast devices fetch media from the server themselves, so the one thing
casting needs is an address the device can reach:

- On a flat LAN this works out of the box: the server auto-detects
  its LAN address and offers plain-HTTP URLs, which the default cast
  receiver plays without any TLS setup.
- `WAXDECK_ADVERTISE_BASE` overrides the auto-detected address when
  the guess is wrong (multiple interfaces, NAT between the device and
  the server).
- An HTTPS public base works too, but cast devices require a
  publicly trusted certificate and often ignore LAN DNS; when in
  doubt, the LAN address is the reliable path.

The connection check, behind the device picker's overflow, is where
this is read. It has two halves. The first is this server reaching
itself through each candidate address and saying, in plain language,
what a cast device would likely make of it
(`GET /api/v1/player/cast/preflight`). The second is a real device
doing the reaching: pick a speaker under "Test on a device" and it is
handed a second of silence at each address in turn
(`POST /api/v1/player/cast/preflight/{endpointId}`). What counts is the
speaker actually coming and fetching it - not what it says about
itself, since a Chromecast reports that it is playing while it is
still looking up a name it will never find. That half is what catches
the failures the server cannot see, because they are the device's: a
name it resolves differently, a certificate authority it does not
trust, a route it does not have.

Testing takes the speaker over for a second, so it asks first. A
Chromecast running somebody else's app or playing for another sender,
a renderer playing or holding something paused, a speaker with a
WaxDeck queue on it, and one already being tested all refuse and say
what is there rather than interrupting it. The speaker is held for the
few seconds the test runs, so sending a queue to it meanwhile is
refused the same way instead of colliding with the test.

Discovery uses mDNS and SSDP, which are multicast. The compose stack
runs the server on the host's network, so it works as shipped;
`WAXDECK_CAST_DISCOVERY=false` turns it off. Where multicast never
arrives (Docker Desktop, or the server moved onto Docker's network),
the options are:

- List devices statically and skip discovery:
  `WAXDECK_CAST_DEVICES="Kitchen speaker=192.168.1.50:8009"` and
  `WAXDECK_DLNA_DEVICES="http://192.168.1.60:8200/rootDesc.xml"`, with
  `WAXDECK_ADVERTISE_BASE` set to the host's LAN address, since the
  server would otherwise advertise its container address.
- A macvlan network or an avahi reflector, for setups that already
  use them.

DLNA renderers receive plain-HTTP URLs always (most speak no TLS) and
audio as mp3, or the original bytes for mp3 and wav sources.

## Jukebox

With `WAXDECK_JUKEBOX=true` the server's own audio output appears as
an endpoint named by `WAXDECK_JUKEBOX_NAME` (default "Server audio"):
the box wired to the amplifier becomes a target like any speaker. It
needs the streaming engine (audio arrives as WAV) and a player
command on the host, `aplay` by default; PipeWire hosts set
`WAXDECK_JUKEBOX_CMD="pw-cat -p -"`. Under Docker, mount the sound
device (`/dev/snd`).

## How control works

Controllers talk to the server, never to devices, so control survives
the controlling phone sleeping. Live verbs ride the same WebSocket
the app already holds; endpoint and session lists are plain API
surfaces (`/api/v1/player/endpoints`, `/api/v1/player/sessions`) any
client can use. A client playing its own audio applies your taps
instantly and mirrors state to the server about every five seconds,
so remote observers track it without playback ever waiting on the
network.
