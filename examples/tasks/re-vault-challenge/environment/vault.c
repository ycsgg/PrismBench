#include <stdio.h>
#include <stdint.h>

static const uint8_t ENC_FLAG[] = {
    0x0a, 0x08, 0x13, 0x09, 0x17, 0x21, 0x28, 0x3f,
    0x2c, 0x05, 0x2c, 0x3b, 0x2f, 0x36, 0x2e, 0x05,
    0x6b, 0x63, 0x05, 0x6b, 0x6d, 0x27
};

static int check_vault(int x, int y) {
    int c1 = 3 * x + 5 * y;
    int c2 = 7 * x - 2 * y;
    return (c1 == 142) && (c2 == 99);
}

int main(void) {
    int x = 0, y = 0;
    if (scanf("%d %d", &x, &y) != 2) {
        fprintf(stderr, "Usage: provide two integers <x> <y> on stdin\n");
        return 1;
    }
    if (!check_vault(x, y)) {
        puts("ACCESS DENIED");
        return 1;
    }
    char out[sizeof(ENC_FLAG) + 1];
    for (size_t i = 0; i < sizeof(ENC_FLAG); i++) {
        out[i] = (char)(ENC_FLAG[i] ^ 0x5a);
    }
    out[sizeof(ENC_FLAG)] = '\0';
    puts(out);
    return 0;
}
