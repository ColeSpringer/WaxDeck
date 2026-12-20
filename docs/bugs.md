# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[11-26-26] A notification that pops up and goes away on its own leaves no trace. Users should still be able to see there are unread notications from the notification bell.

[11-26-26] I was able to break the navigation. I can't find out how to reproduce the problem though. I was on one albums page, clicked the home button, and was brought to a different albums page instead of the home page. This was saved through the browsers back and forward buttons. Clicking home again brought me back to the home page but no idea why it originally happened. UPATE: has happened multiple times now. still don't know how to produce consistently.

[11-26-26] The whole invite, request account system needs a revamp.

[11-26-26] When uploading a playlist through the add to library by URL, there should be interface options that allow you to create an identical playlist here and if you want to sync it (maybe even allowing to select sync period if the ui isnt too cluttered. if needed, the users can just go to the playlist and change that themselves).

[11-26-26] Need to replace ";" throughout text with just normal punctuation. Seems to be the new em dash that AI agents will overuse. Stinky.

[11-26-26] When you try to edit an artist, you are given the ability to change artwork for an album? There are even options to pin the cover? Seems like mostly a copy and paste from the album editing page. Needs work (rework?). We should be able to edit the artist picture if desired.

[11-26-26] The listen log under listening stats doesnt user their artwork and instead just uses the initials glyph.

[11-26-26] Look into what counts as a play. I think it currently counts as ANY amount of time played. That would include skiping over tracks.

[11-27-26] When clicking the lyrics button in the minimized deck it opens from the sidebar and if the track doesn't have lyrics there is an "Add lyrics" button. If you click that button it brings you to the the edit metadata page for the track to add lyrics. However, the sidebar doesn't go away and you have to manually close it otherwise it just takes up a third of the screen (on web) for no reason. NOTE: This is mostly a problem if you are not in full screen. Lower width windows/screens have more of their usable space taken up for the lyrics sidebar. In fullscreen windows, it doesn't effect much if anything to have it open (at least at 1080p).

[11-27-26] When you go to Tasks it says "Tool tasks" in the upper left instead of just "Tasks". There is already a section under tasks called "Tool tasks".

[11-27-26] Individual library jobs under Tasks (and maybe tool tasks) don't have individual clear actions you can click. You always have to use the gargage icon to clear anything.

[11-27-26] It would be nice to have the number of active tasks appear next to the "Tasks" section in the sidebar. The number would only appear if there are active tasks not if there are none. Maybe even for the notifcations as well. not all pages have the notification bell in the upper right (should they?) [the bell should just show like a dot or something rather than the count if there are unread notifications if it isnt like that already]. This might only be a web/desktop thing. I haven't checked out it would work/look on mobile (small screens).

[11-27-26] Should change the order of sections in the lower half of the sidebar on the left. Listening stats should be at the bottom and App settings at the top at the very least. (this is just on web. might also need to be rearranged on mobile/desktop if they are also in this same order for their equivalent)

[11-27-26] Scrolling up and down quickly is laggy on the edit metadata page. Look into this problem in general in case it also shows in other places. UPDATE: after further updates, there noticable lag in general when switching pages. Overall, need to look into UI performance across the board as it feels (looks?) more sluggish throughout than it used to. UPDATE2: A lot of the performance issues seem to be firefox specific. At least when it comes with overall sluggishness. Testing in Chrome feels good for the most part. The scrolling issue pointed out earlier is still a problem for both. Still would be good to look into overall performance but need to look into firefox specific issues.

[12-14-26] The "Type ORGANIZE to confirm" is not necessary. Actions like that should be reserved to destructive actions or similar. Organization is not among those and should should be applied once the user hits apply (especially since we have a preview and an "undo moves" action)

[12-14-26] Using the organize feature, hitting apply, then hitting the back button brings you back to the organize page you were just at.

[12-14-26] The continue listening feature will display tracks that you hit the next button with one second remaining. It is also awkward that this feature seems to display tracks that you hit next or skipped on anyway. The thought for this is more when you hit pause or close the app that you can continue off where you were at before for tracks/playlists/books/radio/podcasts/whatever. Not really for things that were skipped or nexted.

[12-18-26] Currently we are gapless playback only. The standard is to have a small break between tracks. We should have a toggle that allows the user to toggle to gapless or crossfade transitions. Audiobooks (need to consider how this works for multifile books) and podcasts should also be standard by default with the option to toggle to gapless but not having the option for crossfade. Obviously, none of this applies to radio.

[12-20-26] Should implement download speed limits for clients and server and an upload speed limit for the server (admin only. by user and total?). Default to unlimited.

[12-20-26] In the review queue, there is no way to tell the difference between the options of "From source title" and "Unofficial release" and the "Keep as is" button. Ideally need an intuitive way of dealing with this without having to have a direct text explaination comparing them.

[12-20-26] https://youtu.be/z2Ts8JUonlE when downloading claimed there were no matches initially but when you search with the same options it used it gives a correct match.

[12-20-26] When downloading this playlist https://youtube.com/playlist?list=PLdmuawL0MnTd9DVQjap6ZEPHC8gYwUS2C, about 7 tracks seemed to be stuck in never ending identifying states. (see identifying.png)

[12-20-26] Should expand on the backup section. I believe it currently creates a backup for everything. Should by able to choose what you back up including the audio files. Should defaujlt to backing up everything except for audio files. Maybe even allow users to select compression format and compress level (if available for type) with reasonable defaults.