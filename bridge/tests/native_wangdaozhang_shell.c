/* Exercise the actual SDK LetterShell parser, including history allocation. */
#include <assert.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "shell.h"

static size_t received;
static char output[250000];
static size_t used;
static signed short write_output(char *s, unsigned short n)
{
    if (used + n < sizeof(output)) { memcpy(output + used, s, n); used += n; output[used] = 0; }
    return n;
}
static int receive_command(int argc, char **argv)
{
    assert(argc == 2 && !strcmp(argv[0], "impo"));
    received = strlen(argv[1]);
    return 0;
}
const ShellCommand shellCommandList[] = {
    {.attr.value=SHELL_CMD_PERMISSION(0)|SHELL_CMD_TYPE(SHELL_TYPE_USER),
     .data.user={.name="letter",.password="",.desc="test"}},
    {.attr.value=SHELL_CMD_PERMISSION(0)|SHELL_CMD_TYPE(SHELL_TYPE_CMD_MAIN)|SHELL_CMD_DISABLE_RETURN,
     .data.cmd={.name="impo",.function=(int (*)())receive_command,.desc="test"}}
};
const unsigned short shellCommandCount = sizeof(shellCommandList)/sizeof(shellCommandList[0]);
void shellEnter(Shell *shell);
static bool run(unsigned allocation)
{
    Shell shell = {0};
    char *buffer = calloc(1, allocation);
    assert(buffer);
    used = received = 0; output[0] = 0; shell.write = write_output;
    shellInit(&shell, buffer, allocation);
    const char *prefix = "impo ";
    while (*prefix) shellHandler(&shell, *prefix++);
    for (int i = 0; i < 1900; i++) shellHandler(&shell, 'A');
    shellEnter(&shell);
    bool complete = received == 1900 && !strstr(output, "Command is too long");
    shellRemove(&shell); free(buffer);
    return complete;
}
int main(int argc, char **argv)
{
    assert(argc == 2);
    assert(!run(2048));
    assert(run((unsigned)strtoul(argv[1], NULL, 10)));
    puts("Real LetterShell accepts the complete native wire payload.");
}
