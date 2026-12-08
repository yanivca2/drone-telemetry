/* Checks that the framework's assertions pass on equal values. */
#include "test.h"

TEST(framework_checks_pass_on_equal_values) {
    CHECK(1 + 1 == 2);
    CHECK_EQ_INT(sizeof(int) >= 2, 1);
    CHECK_EQ_INT(-3, -3);
    CHECK_EQ_STR("kernel", "kernel");
}
