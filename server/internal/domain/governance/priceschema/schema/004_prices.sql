CREATE TABLE governance_prices (
 provider TEXT NOT NULL,
 model TEXT NOT NULL,
 input_rate INTEGER NOT NULL CHECK(input_rate >= 0),
 output_rate INTEGER NOT NULL CHECK(output_rate >= 0),
 cached_rate INTEGER NOT NULL CHECK(cached_rate >= 0),
 PRIMARY KEY (provider, model)
) STRICT;
