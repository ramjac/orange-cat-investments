/*
 * mdbl.c - Minimal C bootstrap for Moddable XS machine initialization in RePebble Alloy
 *
 * TODO(pebble-watchapp): Implement Pebble C Window/TextLayer UI,
 * vibes_double_pulse() alert vibration, AppMessage inbox/outbox callbacks,
 * and BUTTON_ID_SELECT physical ACK handler once Pebble SDK toolchain is available.
 */

#include <pebble.h>

void xs_init(void) {
    // Moddable XS Virtual Machine runtime bootstrap entrypoint
}

int main(void) {
    xs_init();
    app_event_loop();
    return 0;
}
