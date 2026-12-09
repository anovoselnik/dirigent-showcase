package commandcenter

// Decode terminal sequences as a unit: their trailing letters must never become
// worker controls. Bracketed paste is consumed, not interpreted as shortcuts.
type keyDecoder struct {
	escape   bool
	sequence string
	paste    bool
	pasteEnd string
}

func (d *keyDecoder) read(key byte) (byte, bool) {
	if d.paste {
		const end = "\x1b[201~"
		if key == end[len(d.pasteEnd)] {
			d.pasteEnd += string(key)
			if d.pasteEnd == end {
				d.paste = false
				d.pasteEnd = ""
			}
		} else {
			d.pasteEnd = ""
			if key == 27 {
				d.pasteEnd = "\x1b"
			}
		}
		return 0, false
	}
	if key == 27 {
		d.escape = true
		d.sequence = ""
		return 0, false
	}
	if !d.escape {
		return key, true
	}
	if d.sequence == "" {
		if key == '[' || key == 'O' {
			d.sequence = string(key)
		} else {
			d.escape = false
		}
		return 0, false
	}
	if key >= 0x40 && key <= 0x7e {
		sequence := d.sequence + string(key)
		d.escape = false
		d.sequence = ""
		switch sequence {
		case "[A", "OA":
			return 'k', true
		case "[B", "OB":
			return 'j', true
		case "[5~":
			return 'u', true
		case "[6~":
			return 'd', true
		case "[F", "OF", "[4~":
			return 'g', true
		case "[200~":
			d.paste = true
		}
		return 0, false
	}
	// Keep consuming malformed or oversized sequences until their final byte.
	if len(d.sequence) < 16 {
		d.sequence += string(key)
	}
	return 0, false
}
