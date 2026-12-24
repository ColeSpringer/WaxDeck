# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[11-26-26] The whole invite, request account system needs a revamp.

[12-20-26] Should implement download speed limits for clients and server and an upload speed limit for the server (admin only. by user and total?). Default to unlimited.

[12-20-26] Should expand on the backup section. I believe it currently creates a backup for everything. Should by able to choose what you back up including the audio files. Should defaujlt to backing up everything except for audio files. Maybe even allow users to select compression format and compress level (if available for type) with reasonable defaults.

[12-21-26] When editing an artist I noticed it says "a provider" for the music brainz artist ID when it should specify the provider. In general, we should be trying to specify the actual provider of the metadata wether that is from sources like musicbrainz, a user edit, the source file, etc.

[12-21-26] Should be able to set album genres. Setting an album genre should add (or set/overwrite?) the genre to its tracks as well. Should still be able to edit track genre as desired.

[12-21-26] When approving a musicbrainz match, all the information is not filled out for albums and tracks. For example, the album is still missing the barcode, label, catalog number, media, etc. that we have fields for already (im sure we are missing fields too that should be added and filled out). Tracks are also missing a lot of information that should be filled out (we are not even filling out the track total). The goal is to pull complete and accurate metadata from our sources and to allow edits for users to update what may be missing (or find inaccurate) as they desire (as long as they have edit permissions).

[12-21-26] In the review queue, when one of the album options given to the user to select matches an album already in the library it should indicate that somehow. That way it's easier for users to select the same album for tracks that were added later. Sometimes it can be hard to tell the difference as musicbrainz can have multiple entries with very minor changes. We would need to consider the case where 2 (or more) tracks of an album are in the review queue. When you select/approve which album for one track, we need to make sure the other track updates its identifiers with the indicator that one of the albums is in the library (assuming it was given as an option to this second track (why wouldnt it?)).

[12-21-26] In the album page the letter shortcuts on the right overlap the scrollbar. You can only see part of the scrollbar either at the very top of the page or very bottom. Should find and fix other instances of this type of UI clash issue.

[12-21-26] In music over pretty much all sections, there is a "Most First" button. It sorts the relavant objects from high to low based on relavant criteria but the wording doesn't make sense for all sections to have there. I think a general overhaul of those overhead sort buttons is needed for the sections (can even remove them if a sort doesn't really make sense for anything other than A-Z such as genre). (books have this same thing going on. i havent checked podcasts or radio)

[12-21-26] Track metadata editor should show track length. Should be able to edit where track starts and ends.

[12-23-26] Can't open to track or album details from the minimized deck player.

[12-23-26] Cover art archive (and other sources) can stall out on a approved track and the track keeps its youtube cover art. Do we have/need a way to re-acquire the cover art from the approved album? In general im not sure we have a good system to deal with timeouts or slow/unresponsive connections to our sources.

[12-23-26] Some notications errors are not kept anywhere. I got a long error and didn't read it right away. I assumed it would show in the notification bell or side bar but it was in neither. i never interacted with a pop up that might have cleared it.

[12-23-26] When approving an album and then going to the albums page, it can say "various artists" even though the album from the source clearly has only one album artist. I think this happens when tracks within the album have more than 1 artist but that shouldn't change the album artist.

[12-23-26] If you approve a track in the reveiw queue and then you undo a decision using the pop up the track doesn't go back to the review queue or gives any indication of what did or should have happened.

[12-23-26] In the review queue, when a track doesn't come back with a candidate and you try the "Search again" button after changing some of the information nothing happens. That might be fine but there is no feedback that anything occured.

[12-23-26] Sometime's the artwork says "From ..." or "Art from ....". Should be consistent. Should use the latter.

[12-23-26] When adding a playlist from url, the "Make a playlist from it" should appear at the bottom instead of right underneath the text entry box. Putting it right underneath causes the entire popup to shift downward repeatedly depending on what you select. Looks better if everything just appears from the bottom.