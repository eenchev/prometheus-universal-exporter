package pagekit

// KeepPlaceScript defines keepPlace(content, swap), with which the pages that
// refresh themselves put their new content in: the keyboard's focus, how far
// each wide table is scrolled and what was opened are as they were. A page
// places it in its script.
var KeepPlaceScript = pageFile("keep-place.js")
