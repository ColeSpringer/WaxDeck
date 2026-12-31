# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[12-27-26] Playlist entries should not have the visible x icon that users can click for each track. It would be too easy to accidentally press. Remove from playlist should be in the "More for" dot menu.

[12-27-26] Playlist entries should have the ability to move by long pressing the track. That would allow us to remove the drag to move icon for each track which just adds visual clutter. It is also simply more intuitive this way.

[12-27-26] The playlist search currently has "Search the library" when it should be "Search the playlist". Unless it's meant to be for adding tracks? That should not be what its being used for. It should just be for filtering/finding tracks already in the playlist. Can also remove the little plus sign in the playlist search bar because this should not be for adding anything.

[12-27-26] Remove the "Clear username" button from admin creation and login if it is there. Unnecessary

[12-29-26] For the edit metadata page for a track, if the track was downloaded from youtube it only shows the address without the identifier. So they all look they have the same origin until you click on the origin to actually see the identifier information.

[12-29-26] There is no way to set anything as explicit from what I can tell. Musicbrainz (or any provider i believe) doesn't provide this so it has to be done manually (which i thought we already implemented? or maybe that was just the permissions system for it).

[12-30-26] With the window between 840 and 1199 px wide, an open side panel (queue or lyrics) lies over the page's scrollbar, so it can't be seen or dragged until the panel is closed. The A to Z indexes already make room for the panel, every other page does not. Pages pick their layout from the window's width, so just making room would squeeze desktop layouts into as little as 256 px. The fix is to have pages pick their layout from the width they are actually given.

[12-30-26] In the bulk edit form, genres in Greek, Russian and other non-Latin alphabets count as different when only their accents differ (Λαϊκά and Λαικα, or a Russian name with ё and with е). The server treats them as one, so if the selected tracks mix both spellings, the form shows two genres, and removing one takes both off more tracks than it says. Latin letters are fine. The fix is for the app to compare those letters the way the server does.

[12-31-26] Do clients have the ability to clear downloads or remove individual downloads? I can't tell from the web client.

[12-31-26] There should be an easy way to download all tracks (or all albums or both). It would be directly in the albums or tracks sections. For audiobooks and podcasts we can have something similar but podcasts should limit it to downloading a show at a time not all shows as that would potentially be a huge amount of files. So the download all episodes option or button would only show on a show page.

[12-31-26] When adding a podcast, should have the ability to set how many episodes (if any) you want to download (latest, last 5, all?. default to not downloading). (if choosing to download, should what the user picks be the default for that podcast going forward for downloads (latest only, last 5, all, etc.)). (maybe have the "last 5" default to 5 but have the number editable?)

[12-31-26] URL downloads (and episodes of YouTube shows) fail while YouTube is holding the server back as a bot ("Sign in to confirm you're not a bot"), even with WaxSeal up and healthy. It was noticed after a make reset, but the reset and the images have nothing to do with it, and the block passes by itself within minutes. Every download first looks the video up through WaxTap's own clients. When that lookup is refused the download stops there, so WaxSeal is never asked for the audio. The task then retries for about two minutes, which is shorter than the block, and fails for good. The fix is to let the download go on to WaxSeal when the lookup is refused, and to keep retrying for longer than a block lasts. Not known yet: what sets the block off, and whether WaxSeal gets through a real one (it was only tried with a faked one).

[12-31-26] If a URL download fails for some reason, there should an option for a user to click to retry that task. currently there is only the clear option that shows. (might need to take into account partial failures. like if a playlist fails midwaythrough for example.)