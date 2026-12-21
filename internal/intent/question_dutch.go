package intent

import "regexp"

const dutchVerb = `(?:is|zijn|was|waren|ben|bent|heb|hebt|heeft|hebben|had|hadden|zei|zeiden|moet|moeten|kan|kun|kunnen|ga|gaat|gaan|doe|doet|doen|deed|deden|zal|zullen|wil|wilt|willen|mag|komt|kom|komen|staat|staan|zit|zitten|kost|kostte|duurt|duurde|begint|begon|heet|woont|werkt|gebeurt|gebeurde)`

// A Dutch question word alone also opens exclamations ("wat een dag") and
// subordinate clauses ("wanneer het regent ..."), so it counts only when a verb
// follows, directly or after the noun or measure it asks about. A trailing
// question mark is recognized separately.
var dutchQuestion = regexp.MustCompile(`^(?:(?:wat|wie|waar|wanneer|waarom|hoe|hoeveel)|hoe (?:laat|lang|vaak|ver|oud|groot|duur)|(?:hoeveel|welke|welk) [\pL\pN'’-]+) ` + dutchVerb + `(?:[ ?.!,]|$)`)
