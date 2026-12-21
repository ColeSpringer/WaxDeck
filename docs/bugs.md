# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[11-26-26] A notification that pops up and goes away on its own leaves no trace. Users should still be able to see there are unread notications from the notification bell.

[11-26-26] The whole invite, request account system needs a revamp.

[11-26-26] When uploading a playlist through the add to library by URL, there should be interface options that allow you to create an identical playlist here and if you want to sync it (maybe even allowing to select sync period if the ui isnt too cluttered. if needed, the users can just go to the playlist and change that themselves).

[11-26-26] When you try to edit an artist, you are given the ability to change artwork for an album? There are even options to pin the cover? Seems like mostly a copy and paste from the album editing page. Needs work (rework?). We should be able to edit the artist picture if desired.

[11-26-26] The listen log under listening stats doesnt user their artwork and instead just uses the initials glyph.

[11-26-26] Look into what counts as a play. I think it currently counts as ANY amount of time played. That would include skiping over tracks.

[11-27-26] Individual library jobs under Tasks (and maybe tool tasks) don't have individual clear actions you can click. You always have to use the gargage icon to clear anything.

[11-27-26] It would be nice to have the number of active tasks appear next to the "Tasks" section in the sidebar. The number would only appear if there are active tasks not if there are none. Maybe even for the notifcations as well. not all pages have the notification bell in the upper right (should they?) [the bell should just show like a dot or something rather than the count if there are unread notifications if it isnt like that already]. This might only be a web/desktop thing. I haven't checked out it would work/look on mobile (small screens).

[11-27-26] Scrolling up and down quickly is laggy on the edit metadata page. Look into this problem in general in case it also shows in other places. UPDATE: after further updates, there noticable lag in general when switching pages. Overall, need to look into UI performance across the board as it feels (looks?) more sluggish throughout than it used to. UPDATE2: A lot of the performance issues seem to be firefox specific. At least when it comes with overall sluggishness. Testing in Chrome feels good for the most part. The scrolling issue pointed out earlier is still a problem for both. Still would be good to look into overall performance but need to look into firefox specific issues.

[12-14-26] The continue listening feature will display tracks that you hit the next button with one second remaining. It is also awkward that this feature seems to display tracks that you hit next or skipped on anyway. The thought for this is more when you hit pause or close the app that you can continue off where you were at before for tracks/playlists/books/radio/podcasts/whatever. Not really for things that were skipped or nexted.

[12-18-26] Currently we are gapless playback only. The standard is to have a small break between tracks. We should have a toggle that allows the user to toggle to gapless or crossfade transitions. Audiobooks (need to consider how this works for multifile books) and podcasts should also be standard by default with the option to toggle to gapless but not having the option for crossfade. Obviously, none of this applies to radio.

[12-20-26] Should implement download speed limits for clients and server and an upload speed limit for the server (admin only. by user and total?). Default to unlimited.

[12-20-26] In the review queue, there is no way to tell the difference between the options of "From source title" and "Unofficial release" and the "Keep as is" button. Ideally need an intuitive way of dealing with this without having to have a direct text explaination comparing them.

[12-20-26] Should expand on the backup section. I believe it currently creates a backup for everything. Should by able to choose what you back up including the audio files. Should defaujlt to backing up everything except for audio files. Maybe even allow users to select compression format and compress level (if available for type) with reasonable defaults.