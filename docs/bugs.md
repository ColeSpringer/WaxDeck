# Bugs

List of current bugs or correctness issues. Also an area for me to keep my rambling where what I want to add is not clear.

[12-21-26] In music over pretty much all sections, there is a "Most First" button. It sorts the relavant objects from high to low based on relavant criteria but the wording doesn't make sense for all sections to have there. I think a general overhaul of those overhead sort buttons is needed for the sections (can even remove them if a sort doesn't really make sense for anything other than A-Z such as genre). (books have this same thing going on. i havent checked podcasts or radio)

[12-27-26] Playlist entries should not have the visible x icon that users can click for each track. It would be too easy to accidentally press. Remove from playlist should be in the "More for" dot menu.

[12-27-26] Playlist entries should have the ability to move by long pressing the track. That would allow us to remove the drag to move icon for each track which just adds visual clutter. It is also simply more intuitive this way.

[12-27-26] The playlist search currently has "Search the library" when it should be "Search the playlist". Unless it's meant to be for adding tracks? That should not be what its being used for. It should just be for filtering/finding tracks already in the playlist. Can also remove the little plus sign in the playlist search bar because this should not be for adding anything.

[12-27-26] Remove the "Clear username" from admin creation and login if it is there. Unnecessary

[12-29-26] For the edit metadata page for a track, if the track was downloaded from youtube it only shows the address without the identifier. So they all look they have the same origin until you click on the origin to actually see the identifier information.

[12-29-26] There is no way to set anything as explicit from what I can tell. Musicbrainz (or any provider i believe) doesn't provide this so it has to be done manually (which i thought we already implemented? or maybe that was just the permissions system for it).

[12-30-26] With the window between 840 and 1199 px wide, an open side panel (queue or lyrics) lies over the page's scrollbar, so it can't be seen or dragged until the panel is closed. The A to Z indexes already make room for the panel, every other page does not. Pages pick their layout from the window's width, so just making room would squeeze desktop layouts into as little as 256 px. The fix is to have pages pick their layout from the width they are actually given.

[12-30-26] In the bulk edit form, genres in Greek, Russian and other non-Latin alphabets count as different when only their accents differ (Λαϊκά and Λαικα, or a Russian name with ё and with е). The server treats them as one, so if the selected tracks mix both spellings, the form shows two genres, and removing one takes both off more tracks than it says. Latin letters are fine. The fix is for the app to compare those letters the way the server does.
