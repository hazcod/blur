package client

import "strings"

// Everyday, non-technical memory: family chats, a bill, appointments, a
// recipe, a booking, a shopping list. Blur serves people who never open a
// terminal, so the recall harness asks about this content in the same casual
// wording as the work content. Every capture is synthetic.

func whatsappScreen(chat string, chats []string, lines ...string) string {
	var b strings.Builder
	b.WriteString("WhatsApp\nChats\nCalls\nUpdates\nStarred\nArchived\nSettings\nSearch or start a new chat\n")
	for _, name := range chats {
		b.WriteString(name + "\n")
	}
	b.WriteString(chat + "\n")
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
	b.WriteString("Type a message\n")
	return b.String()
}

func scenarioEverydayCaptures() []scenarioCapture {
	chats := []string{"Mama", "Lotte", "Jeroen Maes", "Voetbal ouders U9"}
	return []scenarioCapture{
		{label: "wa-mama-dinner", title: "Mama - WhatsApp", app: "net.whatsapp.WhatsApp", at: "2026-11-11 19:05",
			text: whatsappScreen("Mama", chats,
				"Mama  18:58", "Don't forget grandma's birthday dinner on Saturday 21 November at 18:30 at De Pastorie.",
				"Mama  18:59", "Can you bring the dessert?",
				"You  19:03", "Yes! I will bring tiramisu.")},
		{label: "wa-lotte-plumber", title: "Lotte - WhatsApp", app: "net.whatsapp.WhatsApp", at: "2026-11-12 08:10",
			text: whatsappScreen("Lotte", chats,
				"Lotte  08:02", "The plumber comes on Tuesday between 8 and 10 to fix the boiler.",
				"Lotte  08:03", "Can you pick up Finn from football practice on Wednesday at 17:00?",
				"You  08:07", "Sure, I will pick him up.")},
		{label: "wa-lotte-nl", title: "Lotte - WhatsApp", app: "net.whatsapp.WhatsApp", at: "2026-11-13 18:20",
			text: whatsappScreen("Lotte", chats,
				"Lotte  18:15", "De tandarts heeft gebeld: de afspraak van Finn is verzet naar maandag 23 november om 16:00.",
				"You  18:18", "Oké, ik zet het in de agenda.")},
		{label: "mail-energy", title: "Your energy bill for October", app: "com.apple.mail", at: "2026-11-12 07:45",
			text: "Mail\nFile Edit View Mailbox Message Format Window Help\nInbox - Home\nFrom: Lumina Energy <billing@lumina-energy.example>\nTo: Niels Hofmans\nSubject: Your energy bill for October\nDate: 12 November 2026 at 07:31\nDear customer,\nYour energy bill for October is ready. Amount due: 142,37 euro. Please pay before 28 November 2026.\nYou can pay by bank transfer or in the Lumina app.\nKind regards,\nLumina Energy\nReply  Reply All  Forward  Archive  Trash\n"},
		{label: "safari-doctor", title: "Appointment confirmed - Huisartsenpraktijk De Linde", app: "com.apple.Safari", domain: "afspraken.delinde.example", at: "2026-11-13 09:12",
			text: "Huisartsenpraktijk De Linde\nHome  Doctors  Appointments  Contact\nAppointment confirmed\nDr. An Claes\nThursday 19 November 2026 at 10:15\nBring your identity card. Cancel at least 24 hours in advance.\nAdd to calendar  Cancel appointment\n"},
		{label: "safari-recipe", title: "Classic tiramisu - Keuken van Ella", app: "com.apple.Safari", domain: "keukenvanella.example", at: "2026-11-14 17:40",
			text: "Keuken van Ella\nRecipes  Seasonal  Baking  About\nClassic tiramisu\nServes 6, ready in 30 minutes, chill 4 hours\nIngredients\n500 g mascarpone\n4 eggs\n100 g sugar\n300 ml strong espresso\n24 ladyfingers\ncocoa powder\nMethod\nWhisk the egg yolks with the sugar, fold in the mascarpone, dip the ladyfingers in espresso and layer.\nPrint recipe  Save\n"},
		{label: "safari-hotel", title: "Booking confirmation - Hotel Les Sources", app: "com.apple.Safari", domain: "reservations.lessources.example", at: "2026-11-13 21:30",
			text: "Hotel Les Sources\nRooms  Wellness  Restaurant  Contact\nBooking confirmation\nThank you, your stay is confirmed.\nCheck-in: Friday 4 December 2026 from 15:00\nCheck-out: Sunday 6 December 2026 before 11:00\nConfirmation number: HX-48213\nTotal: 318 euro including breakfast\nManage booking  Print\n"},
		{label: "notes-shopping", title: "Shopping list", app: "com.apple.Notes", at: "2026-11-14 16:55",
			text: "Notes\nFile Edit Format View Window Help\niCloud\nAll iCloud\nNotes\nRecently Deleted\nShopping list\nmilk\neggs\nmascarpone\nladyfingers\ncoffee beans\ndishwasher tablets\n"},
		{label: "preview-school", title: "school-letter-november.pdf", app: "com.apple.Preview", at: "2026-11-12 20:15",
			text: "Preview\nFile Edit View Go Tools Window Help\nschool-letter-november.pdf\nBasisschool De Regenboog\nDear parents,\nThe parent-teacher meeting takes place on Thursday 26 November at 19:00 in classroom 2B.\nPlease register with the class teacher, Ms. Vandenberghe, before 20 November.\nPage 1 of 1\n"},
		{label: "safari-parcel", title: "Track your parcel - Pakjespost", app: "com.apple.Safari", domain: "track.pakjespost.example", at: "2026-11-14 12:05",
			text: "Pakjespost\nSend  Receive  Track  Help\nTrack your parcel\nParcel from Elektro Jansen\nStatus: out for delivery\nExpected delivery: Monday 16 November between 12:00 and 15:00\nDeliver to a neighbour  Change delivery\n"},
	}
}

// scenarioCaptures is the whole corpus: work content plus everyday content in
// one store, as a real person's memory mixes them.
func scenarioCaptures() []scenarioCapture {
	return append(scenarioWorkCaptures(), scenarioEverydayCaptures()...)
}
