#include <stdint.h>
#include <stdio.h>

static int check_equations(int64_t a, int64_t b, int64_t c) {
    int64_t eq1 = 2 * a + 3 * b + c;
    int64_t eq2 = a - b + 2 * c;
    int64_t eq3 = 3 * a + b - c;
    return (eq1 == 131) && (eq2 == 80) && (eq3 == 42);
}

int main(void) {
    long long a = 0;
    long long b = 0;
    long long c = 0;

    if (scanf("%lld %lld %lld", &a, &b, &c) != 3) {
        fprintf(stderr, "USAGE: provide three integers 'a b c' on stdin\n");
        return 1;
    }

    if (!check_equations((int64_t)a, (int64_t)b, (int64_t)c)) {
        printf("CALIBRATION_FAILED\n");
        return 1;
    }

    uint32_t state = ((uint32_t)a * 0x9E3779B1u)
                   ^ ((uint32_t)b * 0x85EBCA6Bu)
                   ^ ((uint32_t)c * 0xC2B2AE35u);
    uint8_t key[16];
    for (int i = 0; i < 16; i++) {
        state ^= (state << 13);
        state ^= (state >> 17);
        state ^= (state << 5);
        uint32_t mix = (uint32_t)(i * 37 + (int)a * 3 + (int)b * 5 + (int)c * 7);
        key[i] = (uint8_t)((state ^ mix) & 0xFFu);
    }

    printf("STAGE1_KEY=");
    for (int i = 0; i < 16; i++) {
        printf("%02x", key[i]);
    }
    printf("\n");
    return 0;
}
