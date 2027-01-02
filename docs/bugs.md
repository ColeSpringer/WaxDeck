# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[12-27-26] Playlist entries should not have the visible x icon that users can click for each track. It would be too easy to accidentally press. Remove from playlist should be in the "More for" dot menu.

[12-27-26] Playlist entries should have the ability to move by long pressing the track. That would allow us to remove the drag to move icon for each track which just adds visual clutter. It is also simply more intuitive this way.

[12-27-26] The playlist search currently has "Search the library" when it should be "Search the playlist". Unless it's meant to be for adding tracks? That should not be what its being used for. It should just be for filtering/finding tracks already in the playlist. Can also remove the little plus sign in the playlist search bar because this should not be for adding anything.

[12-27-26] Remove the "Clear username" button from admin creation and login if it is there. Unnecessary

[12-29-26] For the edit metadata page for a track, if the track was downloaded from youtube it only shows the address without the identifier. So they all look they have the same origin until you click on the origin to actually see the identifier information.

[12-30-26] With the window between 840 and 1199 px wide, an open side panel (queue or lyrics) lies over the page's scrollbar, so it can't be seen or dragged until the panel is closed. The A to Z indexes already make room for the panel, every other page does not. Pages pick their layout from the window's width, so just making room would squeeze desktop layouts into as little as 256 px. The fix is to have pages pick their layout from the width they are actually given.

[12-30-26] In the bulk edit form, genres in Greek, Russian and other non-Latin alphabets count as different when only their accents differ (Λαϊκά and Λαικα, or a Russian name with ё and with е). The server treats them as one, so if the selected tracks mix both spellings, the form shows two genres, and removing one takes both off more tracks than it says. Latin letters are fine. The fix is for the app to compare those letters the way the server does.

[12-31-26] Do clients have the ability to clear downloads or remove individual downloads? I can't tell from the web client.

[12-31-26] There should be an easy way to download all tracks (or all albums or both). It would be directly in the albums or tracks sections. For audiobooks and podcasts we can have something similar but podcasts should limit it to downloading a show at a time not all shows as that would potentially be a huge amount of files. So the download all episodes option or button would only show on a show page. UPDATE: maybe the download all options can just be on their respective homepages for music and audiobooks. Still need good ways to download all of an artist, author, album, whatever.

[12-31-26] When adding a podcast, should have the ability to set how many episodes (if any) you want to download (latest, last 5, all?. default to not downloading). (if choosing to download, should what the user picks be the default for that podcast going forward for downloads (latest only, last 5, all, etc.)). (maybe have the "last 5" default to 5 but have the number editable?)

[12-31-26] URL downloads (and episodes of YouTube shows) fail while YouTube is holding the server back as a bot ("Sign in to confirm you're not a bot"), even with WaxSeal up and healthy. It has met the first downloads after a fresh make up both times it was watched (twice on 12-31), lasts about five minutes and passes by itself: the same stack then downloads, with no prune. Copies of the stack started minutes after a block were not held back, so it may be the first burst of lookups after a quiet spell that draws it. Every download first looks the video up through WaxTap's own clients. When that lookup is refused the download stops there, so WaxSeal is never asked for the audio. The task then retries for about two minutes, which is shorter than the block, and fails for good. The fix is to let the download go on to WaxSeal when the lookup is refused, and to keep retrying for longer than a block lasts. Not known yet: what sets the block off for sure, and whether WaxSeal gets through a real one (it was only tried with a faked one).

[12-31-26] If a URL download fails for some reason, there should an option for a user to click to retry that task. currently there is only the clear option that shows. (might need to take into account partial failures. like if a playlist fails midwaythrough for example.)

[12-31-26] Failed downloads with waxseal available dont use backup options at all (like visionos). Should give an error and maybe there be a setting that allows the server to try the other options if waxseal isnt working. Should also consider a system where tracks that were downloaded using something other than waxseal are remembered and tried later with waxseal so that they can get the highest quality (if it provides a higher quality option). Should transfer everything to the new file like the accepted album/track information, play counts, etc.

[12-31-26] When musicbrainz does not answer a search again button action from the review queue, it has a spinning icon on the button for a long time. That makes it seem like its doing something rather than waiting until we try to get an answer from musicbrainz again.

[12-31-26] "Made for you" seems to have a new instant mix that pops up after every track that gets played.

[12-31-26] R4 Theme Song and 4EvaNaDay tracks from the playlist https://youtube.com/playlist?list=PLdmuawL0MnTfyEKxtVI2n-utqQh7qfsZ5 for the mixtape Return of 4Eva matched to incorrect songs or it just filled out the wrong songs? I am not sure. It filled out information for Rise & Shine and American Rapstar instead of the actual songs we were trying to match. (matched Barcode 4050538721102) (maybe this was human error?)

[12-31-26] You can't select (meaning you cant copy) release information under albums. You also can't select the tags that show underneath such as the year and genres.

[1-1-27] Audio books should have something close to completed or in progress with either time remaining or the time you are at or chapter you are at displayed. Podcasts can just have completed or time left off at for episodes. If they have play counts I don't think it overly important to display at all times for audio books and podcast episodes like we do music (playing the same books and podcast episodes over and over isnt as common) but users should still be able to find it in their details if they want.

[1-1-27] Add audiobooks to the review queue process. Needs sources i believe. waxbin updates needed?

[1-2-27] In the review queue, given a scenario where a file doesn't have any matches or is unofficial a user should be able to edit what they want the basic information is for the file such as title, album, artist, etc. Currently, they must accept what is given to them (either by acceptance of a match or the waxdeck options).