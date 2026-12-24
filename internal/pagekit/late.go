package pagekit

// LateScript defines late, lateButton and lateAnswer, with which every page
// says that it waits for an answer: only once the answer is late, and always
// in the same way, with the .to-come lines and the [aria-busy] button of
// Style. A page places it in its script.
var LateScript = pageFile("late.js")
